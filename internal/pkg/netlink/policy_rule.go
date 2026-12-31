package netlink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const fibRuleHeaderSize = 12

// PolicyRule selects a table by bound output device or local origin.
// A valid Source restricts a local rule to one address, including on relookup.
type PolicyRule struct {
	Family          int
	Priority        uint32
	Table           uint32
	OutputInterface string
	LocalOnly       bool
	Source          netip.Addr
	SuppressDefault bool
	Protocol        int

	// Retain rules outside the subset we can encode for collision checks,
	// but never match them to a managed rule or issue a lossy delete.
	unmanaged     bool
	excludesLocal bool
	inverted      bool
}

// MayRouteLocalDefault reports whether a rule could redirect a new unbound,
// unmarked local flow before it reaches the main default route.
func (r PolicyRule) MayRouteLocalDefault() bool {
	if r.inverted {
		return !r.SuppressDefault
	}
	return !r.excludesLocal && r.OutputInterface == "" && !r.Source.IsValid() && !r.SuppressDefault
}

func AddPolicyRule(rule PolicyRule) error {
	msg, err := policyRuleMessage(rule)
	if err != nil {
		return err
	}
	if err := send(unix.RTM_NEWRULE, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL, msg); err != nil {
		return fmt.Errorf("add policy rule: %w", err)
	}
	return nil
}

func DeletePolicyRule(rule PolicyRule) error {
	msg, err := policyRuleMessage(rule)
	if err != nil {
		return err
	}
	err = send(unix.RTM_DELRULE, unix.NLM_F_REQUEST|unix.NLM_F_ACK, msg)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete policy rule: %w", err)
	}
	return nil
}

func PolicyRules() ([]PolicyRule, error) {
	var rules []PolicyRule
	for _, family := range []int{FamilyIPv4, FamilyIPv6} {
		messages, err := ruleDump(family)
		if err != nil {
			return nil, err
		}
		for _, msg := range messages {
			if msg.Header.Type != unix.RTM_NEWRULE {
				continue
			}
			rule, ok := parsePolicyRule(msg.Data)
			if ok && !policyRuleExists(rule, rules) {
				rules = append(rules, rule)
			}
		}
	}
	return rules, nil
}

func policyRuleMessage(rule PolicyRule) ([]byte, error) {
	if rule.unmanaged {
		return nil, errors.New("cannot encode policy rule with unsupported selectors")
	}
	if rule.Family != FamilyIPv4 && rule.Family != FamilyIPv6 {
		return nil, errors.New("policy rule family is invalid")
	}
	if rule.Priority == 0 {
		return nil, errors.New("policy rule priority is required")
	}
	if rule.Protocol < 0 || rule.Protocol > 255 {
		return nil, errors.New("policy rule protocol is invalid")
	}
	if rule.SuppressDefault {
		if rule.Table != unix.RT_TABLE_MAIN || !rule.LocalOnly {
			return nil, errors.New("default suppression requires a local main table lookup")
		}
	} else if err := validatePolicyRouteTable(rule.Table); err != nil {
		return nil, fmt.Errorf("policy rule: %w", err)
	}
	interfaceName := strings.TrimSpace(rule.OutputInterface)
	if !rule.LocalOnly && (interfaceName == "" || rule.Source.IsValid()) {
		return nil, errors.New("policy rule requires a local selector or output interface")
	}
	msg := make([]byte, fibRuleHeaderSize)
	msg[0] = byte(rule.Family)
	if rule.Table <= 255 {
		msg[4] = byte(rule.Table)
	} else {
		table := make([]byte, 4)
		binary.NativeEndian.PutUint32(table, rule.Table)
		msg = appendAttr(msg, unix.FRA_TABLE, table)
	}
	msg[7] = unix.FR_ACT_TO_TBL

	priority := make([]byte, 4)
	binary.NativeEndian.PutUint32(priority, rule.Priority)
	msg = appendAttr(msg, unix.FRA_PRIORITY, priority)
	if interfaceName != "" {
		msg = appendAttr(msg, unix.FRA_OIFNAME, append([]byte(interfaceName), 0))
	}
	if rule.LocalOnly {
		msg = appendAttr(msg, unix.FRA_IIFNAME, []byte("lo\x00"))
	}
	if rule.SuppressDefault {
		msg = appendAttr(msg, unix.FRA_SUPPRESS_PREFIXLEN, make([]byte, 4))
	}
	if rule.Source.IsValid() {
		family, raw, err := ipFamilyBytes(rule.Source)
		if err != nil || family != rule.Family {
			return nil, errors.New("invalid rule source family")
		}
		msg[2] = byte(rule.Source.BitLen())
		msg = appendAttr(msg, unix.FRA_SRC, raw)
	}
	if rule.Protocol > 0 {
		msg = appendAttr(msg, unix.FRA_PROTOCOL, []byte{byte(rule.Protocol)})
	}
	return msg, nil
}

func parsePolicyRule(data []byte) (PolicyRule, bool) {
	if len(data) < fibRuleHeaderSize {
		return PolicyRule{}, false
	}
	family := int(data[0])
	if family != FamilyIPv4 && family != FamilyIPv6 {
		return PolicyRule{}, false
	}
	attrs := parseAttrs(data[fibRuleHeaderSize:])
	table := attrUint32(attrs[unix.FRA_TABLE])
	if table == 0 {
		table = uint32(data[4])
	}
	source := attrAddr(family, attrs[unix.FRA_SRC])
	suppress := attrs[unix.FRA_SUPPRESS_PREFIXLEN]
	input := strings.TrimRight(string(attrs[unix.FRA_IIFNAME]), "\x00")
	flags := binary.NativeEndian.Uint32(data[8:12])
	otherInput := input != "" && input != "lo"
	unmanaged := otherInput || flags != 0 || data[7] != unix.FR_ACT_TO_TBL ||
		data[1] != 0 || int(data[2]) != source.BitLen() || data[3] != 0
	for kind := range attrs {
		switch kind {
		case unix.FRA_TABLE, unix.FRA_PRIORITY, unix.FRA_IIFNAME, unix.FRA_OIFNAME, unix.FRA_PROTOCOL, unix.FRA_SRC, unix.FRA_PAD:
		case unix.FRA_SUPPRESS_PREFIXLEN:
			// The kernel also emits -1 when suppression is disabled.
			if n := attrUint32(suppress); n != 0 && n != ^uint32(0) {
				unmanaged = true
			}
		default:
			unmanaged = true
		}
	}
	return PolicyRule{
		Source:          source,
		LocalOnly:       input == "lo",
		unmanaged:       unmanaged,
		excludesLocal:   otherInput || attrUint32(attrs[unix.FRA_FWMARK]) != 0,
		inverted:        flags&unix.FIB_RULE_INVERT != 0,
		SuppressDefault: len(suppress) == 4 && attrUint32(suppress) == 0,
		Family:          family,
		Priority:        attrUint32(attrs[unix.FRA_PRIORITY]),
		Table:           table,
		OutputInterface: strings.TrimRight(string(attrs[unix.FRA_OIFNAME]), "\x00"),
		Protocol:        attrUint8(attrs[unix.FRA_PROTOCOL]),
	}, true
}

func policyRuleExists(rule PolicyRule, rules []PolicyRule) bool {
	for _, existing := range rules {
		if existing == rule {
			return true
		}
	}
	return false
}

func ruleDump(family int) ([]syscall.NetlinkMessage, error) {
	data, err := syscall.NetlinkRIB(int(unix.RTM_GETRULE), family)
	if err != nil {
		return nil, fmt.Errorf("read netlink policy rule dump: %w", err)
	}
	messages, err := syscall.ParseNetlinkMessage(data)
	if err != nil {
		return nil, fmt.Errorf("parse netlink policy rule dump: %w", err)
	}
	return messages, nil
}
