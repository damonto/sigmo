//go:build !linux

package modem

import "context"

// The local UIM Remote service requires Linux peer credentials and device IDs.
func (*Modem) vestaChannel(context.Context, ModemPort, uint8) (*vestaChannel, error) {
	return nil, nil
}

// ReaderAssigned is always false outside Linux.
func (*Modem) ReaderAssigned() bool { return false }
