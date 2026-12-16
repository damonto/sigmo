package call

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	imsvoice "github.com/damonto/ims-go/ims/voice"
	"github.com/damonto/ims-go/ims/voice/codec/pcmu"
	pims "github.com/damonto/sigmo/internal/app/ims"
	"github.com/damonto/sigmo/internal/pkg/voicecodec"
)

type bridgeCodec struct {
	amr  voicecodec.AMRCodec
	pcmu bool
}

func mediaBridgeCodec(media imsvoice.NegotiatedMedia) (bridgeCodec, error) {
	local, remote := mediaAudioFormats(media)
	if !media.Negotiated || local.Codec == "" || remote.Codec != local.Codec || remote.ClockRate != local.ClockRate || max(remote.Channels, 1) != max(local.Channels, 1) {
		return bridgeCodec{}, ErrUnsupportedCodec
	}
	switch strings.ToUpper(strings.TrimSpace(string(local.Codec))) {
	case string(voicecodec.CodecAMR):
		return bridgeCodec{amr: voicecodec.CodecAMR}, nil
	case string(voicecodec.CodecAMRWB):
		return bridgeCodec{amr: voicecodec.CodecAMRWB}, nil
	case "PCMU":
		return bridgeCodec{pcmu: true}, nil
	default:
		return bridgeCodec{}, ErrUnsupportedCodec
	}
}

func mediaAudioFormats(media imsvoice.NegotiatedMedia) (imsvoice.AudioFormat, imsvoice.AudioFormat) {
	return media.AudioFormat, media.RemoteFormat
}

func (b *webRTCBridge) formats(codec bridgeCodec) (imsvoice.AudioFormat, imsvoice.AudioFormat, bool) {
	media := b.media.Media()
	current, err := mediaBridgeCodec(media)
	if err != nil || current != codec {
		return imsvoice.AudioFormat{}, imsvoice.AudioFormat{}, false
	}
	local, remote := mediaAudioFormats(media)
	return local, remote, true
}

func amrEncoderMode(codec voicecodec.AMRCodec, modeSet string) (int, error) {
	maximum := 7
	if codec == voicecodec.CodecAMRWB {
		maximum = 8
	} else if codec != voicecodec.CodecAMR {
		return 0, ErrUnsupportedCodec
	}
	modeSet = strings.TrimSpace(modeSet)
	if modeSet == "" {
		return maximum, nil
	}
	selected := -1
	for value := range strings.SplitSeq(modeSet, ",") {
		mode, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || mode < 0 || mode > maximum {
			return 0, ErrUnsupportedCodec
		}
		selected = max(selected, mode)
	}
	if selected < 0 {
		return 0, ErrUnsupportedCodec
	}
	return selected, nil
}

func (b *webRTCBridge) runDownlink(ctx context.Context, codec bridgeCodec) {
	if codec.pcmu {
		if b.opus != nil {
			b.runOpusPCMUDownlink(ctx)
			return
		}
		b.runPCMUPassthroughDownlink(ctx)
		return
	}
	local, _, ok := b.formats(codec)
	if !ok {
		b.stop()
		return
	}
	mode, err := amrEncoderMode(codec.amr, local.ModeSet)
	if err != nil {
		b.stop()
		return
	}
	amr, err := voicecodec.NewAMRTranscoder(codec.amr, mode)
	if err != nil {
		b.stop()
		return
	}

	sequenceNumber := random16()
	timestamp := random32()
	ssrc := random32()
	opusWriter := newOpusDownlinkWriter(b.track, b.opus)
	for {
		packet, err := b.media.ReadPacket(ctx)
		if err != nil {
			b.stop()
			return
		}
		_, remote, ok := b.formats(codec)
		if !ok {
			b.stop()
			return
		}
		var inbound rtp.Packet
		if err := inbound.Unmarshal(packet); err != nil || int(inbound.PayloadType) != remote.PayloadType {
			continue
		}
		payload := voicecodec.AMRPayload{Codec: codec.amr, OctetAligned: remote.OctetAlign}
		if err := payload.UnmarshalBinary(inbound.Payload); err != nil {
			continue
		}
		for frameIndex, frame := range payload.Frames {
			if frame.FrameType == 15 || !frame.Quality {
				continue
			}
			pcm, err := amr.Decode(frame)
			if err != nil {
				b.stop()
				return
			}
			if b.opus != nil {
				timestamp := inbound.Timestamp + uint32(frameIndex*remote.ClockRate/50)
				if err := opusWriter.write(pcm, voicecodec.AMRSampleRate(codec.amr), timestamp, remote.ClockRate); err != nil {
					b.stop()
					return
				}
				continue
			}
			pcm8, err := voicecodec.ResampleLinear(pcm, voicecodec.AMRSampleRate(codec.amr), pcmu.SampleRate)
			if err != nil {
				b.stop()
				return
			}
			out := &rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					PayloadType:    pcmuPayloadType,
					SequenceNumber: sequenceNumber,
					Timestamp:      timestamp,
					SSRC:           ssrc,
				},
				Payload: pcmu.AppendEncode(nil, pcm8),
			}
			if err := b.track.WriteRTP(out); err != nil {
				b.stop()
				return
			}
			sequenceNumber++
			timestamp += uint32(len(pcm8))
		}
	}
}

func (b *webRTCBridge) runPCMUPassthroughDownlink(ctx context.Context) {
	rewriter := newPCMUDownlinkRewriter(random16(), random32(), random32())
	for {
		packet, err := b.media.ReadPacket(ctx)
		if err != nil {
			b.stop()
			return
		}
		_, remote, ok := b.formats(bridgeCodec{pcmu: true})
		if !ok {
			b.stop()
			return
		}
		var inbound rtp.Packet
		if err := inbound.Unmarshal(packet); err != nil || int(inbound.PayloadType) != remote.PayloadType {
			continue
		}
		if err := rewriter.rewrite(inbound, func(out rtp.Packet) error {
			return b.track.WriteRTP(&out)
		}); err != nil {
			b.stop()
			return
		}
	}
}

func (b *webRTCBridge) runUplink(ctx context.Context, track *webrtc.TrackRemote, codec bridgeCodec) {
	if codec.pcmu {
		if strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeOpus) {
			b.runOpusPCMUUplink(ctx, track)
			return
		}
		b.runPCMUPassthroughUplink(ctx, track)
		return
	}
	local, _, ok := b.formats(codec)
	if !ok {
		b.stop()
		return
	}
	mode, err := amrEncoderMode(codec.amr, local.ModeSet)
	if err != nil {
		b.stop()
		return
	}
	amr, err := voicecodec.NewAMRTranscoder(codec.amr, mode)
	if err != nil {
		b.stop()
		return
	}

	sequenceNumber := random16()
	timestamp := random32()
	ssrc := random32()
	var buffer []int16
	frameSamples := voicecodec.AMRSamplesPerFrame(codec.amr)
	input, err := newWebRTCAudioReader(track)
	if err != nil {
		b.stop()
		return
	}
	for {
		inputPCM, inputRate, err := input.read()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				b.stop()
			}
			return
		}
		if input.skipped != 0 {
			timestamp += uint32(len(buffer)) + uint32(uint64(input.skipped)*uint64(voicecodec.AMRSampleRate(codec.amr))/voicecodec.OpusClockRate)
			buffer = buffer[:0]
		}
		pcm, err := voicecodec.ResampleLinear(inputPCM, inputRate, voicecodec.AMRSampleRate(codec.amr))
		if err != nil {
			b.stop()
			return
		}
		buffer = append(buffer, pcm...)
		for len(buffer) >= frameSamples {
			local, _, ok := b.formats(codec)
			if !ok {
				b.stop()
				return
			}
			currentMode, err := amrEncoderMode(codec.amr, local.ModeSet)
			if err != nil || currentMode != mode {
				b.stop()
				return
			}
			chunk := make([]int16, frameSamples)
			copy(chunk, buffer[:frameSamples])
			buffer = buffer[frameSamples:]
			frames, err := amr.Encode(chunk)
			if err != nil {
				b.stop()
				return
			}
			payload, err := (voicecodec.AMRPayload{
				Codec:        codec.amr,
				OctetAligned: local.OctetAlign,
				Frames:       frames,
			}).MarshalBinary()
			if err != nil {
				b.stop()
				return
			}
			out := rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					PayloadType:    uint8(local.PayloadType),
					SequenceNumber: sequenceNumber,
					Timestamp:      timestamp,
					SSRC:           ssrc,
				},
				Payload: payload,
			}
			data, err := out.Marshal()
			if err != nil {
				b.stop()
				return
			}
			if err := b.media.WritePacket(ctx, data); errors.Is(err, pims.ErrCallOnHold) {
				continue
			} else if err != nil {
				b.stop()
				return
			}
			sequenceNumber++
			timestamp += uint32(frameSamples)
		}
	}
}

func (b *webRTCBridge) runPCMUPassthroughUplink(ctx context.Context, track *webrtc.TrackRemote) {
	sequenceNumber := random16()
	timestamp := random32()
	ssrc := random32()
	var firstTimestamp uint32
	firstPacket := true
	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				b.stop()
			}
			return
		}
		if packet.PayloadType != uint8(track.PayloadType()) {
			continue
		}
		if firstPacket {
			firstTimestamp = packet.Timestamp
			firstPacket = false
		}
		local, _, ok := b.formats(bridgeCodec{pcmu: true})
		if !ok {
			b.stop()
			return
		}
		out := rewriteRTPPacketWithSourceTiming(*packet, uint8(local.PayloadType), sequenceNumber, timestamp, firstTimestamp, ssrc)
		data, err := out.Marshal()
		if err != nil {
			b.stop()
			return
		}
		if err := b.media.WritePacket(ctx, data); errors.Is(err, pims.ErrCallOnHold) {
			continue
		} else if err != nil {
			b.stop()
			return
		}
		sequenceNumber++
	}
}
