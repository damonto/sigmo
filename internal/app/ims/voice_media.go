package ims

import (
	"context"
	"slices"
	"time"

	imsvoice "github.com/damonto/ims-go/ims/voice"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func voiceBridgeMediaOffer() imsvoice.MediaOffer {
	return imsvoice.MediaOffer{
		Codecs: voiceBridgeCodecs(),
	}
}

// voiceBridgeCodecs is the single capability list shared by outgoing offers
// and media-session validation. Payload numbers and fmtp details belong to the
// carrier profile negotiated by ims-go, not to this bridge.
func voiceBridgeCodecs() []imsvoice.AudioCodec {
	return []imsvoice.AudioCodec{
		imsvoice.CodecAMRWB,
		imsvoice.CodecAMR,
		imsvoice.CodecPCMU,
	}
}

func imsVoiceConfig() imsvoice.Config {
	return imsvoice.Config{
		PTime:    20 * time.Millisecond,
		MaxPTime: 240 * time.Millisecond,
	}
}

func (c *coordinator) OpenCallMedia(ctx context.Context, modem *mmodem.Modem, callID string) (MediaSession, error) {
	ref, err := c.lookupVoiceCall(ctx, modem, callID)
	if err != nil {
		return nil, err
	}
	media := ref.call.Media()
	if !media.Negotiated || !isSupportedCallMediaCodec(media.Codec) {
		return nil, ErrUnsupportedCodec
	}
	return callMediaSession{call: ref.call}, nil
}

func isSupportedCallMediaCodec(codec imsvoice.AudioCodec) bool {
	return slices.Contains(voiceBridgeCodecs(), codec)
}

type callMediaSession struct {
	call *imsvoice.Call
}

func (s callMediaSession) Media() imsvoice.NegotiatedMedia {
	return s.call.Media()
}

func (s callMediaSession) ReadPacket(ctx context.Context) ([]byte, error) {
	packet, _, err := s.call.ReadRTP(ctx)
	if err != nil {
		return nil, err
	}
	return packet, nil
}

func (s callMediaSession) WritePacket(ctx context.Context, packet []byte) error {
	if s.call.HoldState() != imsvoice.CallHoldNone {
		return ErrCallOnHold
	}
	return s.call.WriteRTP(ctx, packet)
}
