package call

import (
	"crypto/rand"
	"encoding/binary"
	"log/slog"
	"time"

	"github.com/pion/rtp"

	"github.com/damonto/ims-go/ims/voice/codec/pcmu"
)

const maxPCMUSilenceGapSamples = pcmu.SampleRate

func rewriteRTPPacketWithSourceTiming(in rtp.Packet, payloadType uint8, sequenceNumber uint16, timestampBase uint32, firstTimestamp uint32, ssrc uint32) *rtp.Packet {
	header := in.Header
	header.PayloadType = payloadType
	header.SequenceNumber = sequenceNumber
	header.Timestamp = timestampBase + in.Timestamp - firstTimestamp
	header.SSRC = ssrc
	return &rtp.Packet{
		Header:  header,
		Payload: in.Payload,
	}
}

type pcmuDownlinkRewriter struct {
	sequenceNumber uint16
	timestamp      uint32
	ssrc           uint32

	seen                     bool
	lastSourceSequenceNumber uint16
	lastSourceTimestamp      uint32
	lastSourceSamples        uint32
}

func newPCMUDownlinkRewriter(sequenceNumber uint16, timestamp uint32, ssrc uint32) pcmuDownlinkRewriter {
	return pcmuDownlinkRewriter{
		sequenceNumber: sequenceNumber,
		timestamp:      timestamp,
		ssrc:           ssrc,
	}
}

func (r *pcmuDownlinkRewriter) rewrite(in rtp.Packet, write func(rtp.Packet) error) error {
	samples := uint32(len(in.Payload))
	if samples == 0 {
		return nil
	}

	if r.seen {
		if !rtpSequenceNumberAhead(in.SequenceNumber, r.lastSourceSequenceNumber) {
			return nil
		}
		sourceDelta := in.Timestamp - r.lastSourceTimestamp
		if sourceDelta > r.lastSourceSamples {
			gap := sourceDelta - r.lastSourceSamples
			if gap <= maxPCMUSilenceGapSamples {
				if err := r.writeSilence(gap, r.lastSourceSamples, write); err != nil {
					return err
				}
			} else {
				slog.Warn("resync PCMU downlink RTP timestamp",
					"gap_samples", gap,
					"packet_samples", samples,
				)
			}
		}
	} else {
		r.seen = true
	}
	r.lastSourceSequenceNumber = in.SequenceNumber
	r.lastSourceTimestamp = in.Timestamp
	r.lastSourceSamples = samples

	return write(r.packet(in.Payload))
}

func rtpSequenceNumberAhead(current uint16, previous uint16) bool {
	delta := current - previous
	return delta != 0 && delta < 1<<15
}

func (r *pcmuDownlinkRewriter) writeSilence(samples uint32, packetSamples uint32, write func(rtp.Packet) error) error {
	for samples > 0 {
		n := min(samples, packetSamples)
		payload := make([]byte, n)
		for i := range payload {
			payload[i] = pcmu.Silence
		}
		if err := write(r.packet(payload)); err != nil {
			return err
		}
		samples -= n
	}
	return nil
}

func (r *pcmuDownlinkRewriter) packet(payload []byte) rtp.Packet {
	out := rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    pcmuPayloadType,
			SequenceNumber: r.sequenceNumber,
			Timestamp:      r.timestamp,
			SSRC:           r.ssrc,
		},
		Payload: payload,
	}
	r.sequenceNumber++
	r.timestamp += uint32(len(payload))
	return out
}

func random16() uint16 {
	var data [2]byte
	if _, err := rand.Read(data[:]); err != nil {
		return uint16(time.Now().UnixNano())
	}
	return binary.BigEndian.Uint16(data[:])
}

func random32() uint32 {
	var data [4]byte
	if _, err := rand.Read(data[:]); err != nil {
		return uint32(time.Now().UnixNano())
	}
	return binary.BigEndian.Uint32(data[:])
}
