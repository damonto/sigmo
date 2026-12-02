package carrierconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	imsgo "github.com/damonto/ims-go"
	imsvoice "github.com/damonto/ims-go/ims/voice"
)

// callIMSProfiles adapts the validated catalog for Sigmo's media bridge. IMS
// can select a codec for incoming early media before Sigmo answers the call.
func callIMSProfiles(data []byte, profiles *imsgo.CarrierProfiles) (*imsgo.CarrierProfiles, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	changed := false
	for i, entry := range entries {
		filtered, err := rewriteProfileField(entry, "imsVoice", func(voice json.RawMessage) (json.RawMessage, error) {
			return rewriteProfileField(voice, "codecs", removeEVSCodecs)
		})
		if err != nil {
			return nil, err
		}
		if filtered != nil {
			entries[i] = filtered
			changed = true
		}
	}
	if !changed {
		return profiles, nil
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return nil, err
	}
	filtered := new(imsgo.CarrierProfiles)
	if err := filtered.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return filtered, nil
}

// rewriteProfileField replaces matching values inside a validated profile
// object. Preserve key order and spelling so case aliases decode as in ims-go.
func rewriteProfileField(data json.RawMessage, name string, rewrite func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first == nil {
		return nil, err
	}
	if first != json.Delim('{') {
		return nil, errors.New("expected profile object")
	}
	var result json.RawMessage
	var offset int
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if !strings.EqualFold(key.(string), name) {
			continue
		}
		replacement, err := rewrite(value)
		if err != nil {
			return nil, err
		}
		if replacement != nil {
			end := int(decoder.InputOffset())
			start := end - len(value)
			result = append(result, data[offset:start]...)
			result = append(result, replacement...)
			offset = end
		}
	}
	if result == nil {
		return nil, nil
	}
	return append(result, data[offset:]...), nil
}

func removeEVSCodecs(data json.RawMessage) (json.RawMessage, error) {
	var codecs []json.RawMessage
	if err := json.Unmarshal(data, &codecs); err != nil {
		return nil, err
	}
	kept := codecs[:0]
	for _, raw := range codecs {
		var codec struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &codec); err != nil {
			return nil, err
		}
		if !strings.EqualFold(strings.TrimSpace(codec.Name), string(imsvoice.CodecEVS)) {
			kept = append(kept, raw)
		}
	}
	if len(kept) == len(codecs) {
		return nil, nil
	}
	// An empty list lets ims-go use its standard speech and DTMF defaults.
	return json.Marshal(kept)
}
