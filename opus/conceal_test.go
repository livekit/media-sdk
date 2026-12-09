// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// 	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:build cgo

package opus

import (
	"math"
	"slices"
	"testing"

	prtp "github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/logger"

	"github.com/livekit/media-sdk"
	"github.com/livekit/media-sdk/mixer"
	"github.com/livekit/media-sdk/rtp"
)

const frameSamples = testRate / rtp.DefFramesPerSec

// A tone that glides, so PLC (which extends the last pitch) cannot guess it exactly.
func glideTone() []media.PCM16Sample {
	frames := make([]media.PCM16Sample, testFrames)
	phase := 0.0
	for f := range frames {
		frames[f] = make(media.PCM16Sample, frameSamples)
		for i := range frameSamples {
			k := float64(f*frameSamples+i) / float64(testFrames*frameSamples)
			phase += 2 * math.Pi * (300 + 900*k) / testRate
			frames[f][i] = int16(0.5 * math.MaxInt16 * math.Sin(phase))
		}
	}
	return frames
}

func encodeFEC(t *testing.T, frames []media.PCM16Sample) []Sample {
	var packets []Sample
	enc, err := EncodeWith(media.NewFrameWriter[Sample](&packets, testRate), 1,
		EncodeOptions{Bitrate: 24000, FEC: true, PacketLossPercent: 20}, logger.GetLogger())
	require.NoError(t, err)
	for _, f := range frames {
		require.NoError(t, enc.WriteSample(f))
	}
	return packets
}

type rtpTest struct {
	t   *testing.T
	out media.PCM16Sample
	dec *RTPDecoder
	pkt []Sample
}

func newRTPTest(t *testing.T, packets []Sample) *rtpTest {
	r := &rtpTest{t: t, pkt: packets}
	var err error
	r.dec, err = DecodeRTP(media.NewPCM16BufferWriter(&r.out, testRate), 1, logger.GetLogger())
	require.NoError(t, err)
	return r
}

func (r *rtpTest) send(seq int) {
	r.t.Helper()
	h := &prtp.Header{SSRC: 1, SequenceNumber: uint16(60000 + seq), Timestamp: uint32(seq * frameSamples)}
	require.NoError(r.t, r.dec.HandleRTP(h, r.pkt[seq]))
}

// silentFrames counts 20 ms windows of the output that are digital silence.
func silentFrames(x media.PCM16Sample) int {
	n := 0
	for f := 0; f+frameSamples <= len(x); f += frameSamples {
		if peak(x[f:f+frameSamples]) == 0 {
			n++
		}
	}
	return n
}

func TestDecodeRTPIsolatedLoss(t *testing.T) {
	r := newRTPTest(t, encodePackets(t, loudTone(), 1))
	lost := []int{10, 25, 26, 40}
	for i := range testFrames {
		if !slices.Contains(lost, i) {
			r.send(i)
		}
	}
	// The packet after each gap fills it: same duration as the source, no silent frame.
	require.Len(t, r.out, testFrames*frameSamples)
	require.Zero(t, silentFrames(r.out))
	st := r.dec.Stats()
	require.EqualValues(t, 3, st.FECFrames) // one per gap, the frame before the next packet
	require.EqualValues(t, 1, st.PLCFrames) // the first frame of the two-packet gap
}

func TestDecodeRTPMixerConceals(t *testing.T) {
	r := newRTPTest(t, encodePackets(t, loudTone(), 1))
	for i := range 10 {
		r.send(i)
	}
	// The mixer runs dry twice before packet 12 arrives: packets 10 and 11 are already played.
	require.True(t, r.dec.Conceal(frameSamples))
	require.True(t, r.dec.Conceal(frameSamples))
	r.send(12)
	r.send(10) // late: its time has passed
	for i := 13; i < testFrames; i++ {
		r.send(i)
	}
	require.Len(t, r.out, testFrames*frameSamples) // 10 and 11 concealed, 10 dropped when it arrives late
	require.Zero(t, silentFrames(r.out))
	st := r.dec.Stats()
	require.EqualValues(t, 2, st.PLCFrames)
	require.Zero(t, st.FECFrames)
	require.EqualValues(t, 1, st.LatePackets)
}

func TestDecodeRTPJitterNotLoss(t *testing.T) {
	r := newRTPTest(t, encodePackets(t, loudTone(), 1))
	for i := range 10 {
		r.send(i)
	}
	// Packet 10 is only late: concealed meanwhile, then played on arrival (the mixer drops the excess).
	require.True(t, r.dec.Conceal(frameSamples))
	for i := 10; i < testFrames; i++ {
		r.send(i)
	}
	require.Len(t, r.out, (testFrames+1)*frameSamples)
	require.Zero(t, r.dec.Stats().LatePackets)
}

func TestDecodeRTPBurstOverCap(t *testing.T) {
	r := newRTPTest(t, encodePackets(t, loudTone(), 1))
	for i := range 10 {
		r.send(i)
	}
	maxFrames := int(MaxConcealment / rtp.DefFrameDur)
	for range maxFrames {
		require.True(t, r.dec.Conceal(frameSamples))
	}
	// Past the cap, the mixer buffers again and plays silence, as without concealment.
	require.False(t, r.dec.Conceal(frameSamples))
	r.send(20)
	require.Len(t, r.out, (10+maxFrames+1)*frameSamples)

	// Same burst, detected only when the next packet arrives: filled up to the cap.
	r = newRTPTest(t, encodePackets(t, loudTone(), 1))
	for i := range 10 {
		r.send(i)
	}
	r.send(20)
	require.Len(t, r.out, (10+maxFrames+1)*frameSamples)
	require.Zero(t, silentFrames(r.out))
}

func TestDecodeRTPReordered(t *testing.T) {
	r := newRTPTest(t, encodePackets(t, loudTone(), 1))
	for i := range testFrames {
		switch i {
		case 10:
			r.send(11)
			r.send(10) // reordered: 11 already filled its frame
		case 11:
		default:
			r.send(i)
		}
	}
	r.send(30) // duplicate
	require.Len(t, r.out, testFrames*frameSamples)
	require.Zero(t, silentFrames(r.out))
	require.EqualValues(t, 2, r.dec.Stats().LatePackets)
}

func TestDecodeRTPSequenceRestart(t *testing.T) {
	r := newRTPTest(t, encodePackets(t, loudTone(), 1))
	for i := range 10 {
		r.send(i)
	}
	// A new SSRC, or a jump far back, starts over instead of being dropped as late.
	require.NoError(t, r.dec.HandleRTP(&prtp.Header{SSRC: 2, SequenceNumber: 5, Timestamp: uint32(5 * frameSamples)}, r.pkt[10]))
	require.NoError(t, r.dec.HandleRTP(&prtp.Header{SSRC: 2, SequenceNumber: 6, Timestamp: uint32(6 * frameSamples)}, r.pkt[11]))
	require.NoError(t, r.dec.HandleRTP(&prtp.Header{SSRC: 2, SequenceNumber: 1000, Timestamp: uint32(1000 * frameSamples)}, r.pkt[12]))
	require.NoError(t, r.dec.HandleRTP(&prtp.Header{SSRC: 2, SequenceNumber: 1, Timestamp: uint32(frameSamples)}, r.pkt[13]))
	require.Len(t, r.out, 14*frameSamples+int(MaxConcealment/rtp.DefFrameDur)*frameSamples)
	require.Zero(t, r.dec.Stats().LatePackets)
}

func TestDecodeRTPFEC(t *testing.T) {
	frames := glideTone()
	src := slices.Concat(frames...)
	packets := encodeFEC(t, frames)
	const lost = 30
	// The lost frame as decoded: delayed by up to one frame of encoder lookahead.
	recovered := func(out media.PCM16Sample) float64 {
		return delayedCorrelation(out[lost*frameSamples:(lost+1)*frameSamples+maxDelay], src[lost*frameSamples:(lost+1)*frameSamples])
	}

	// FEC: the packet after the gap arrives before the gap is played.
	fec := newRTPTest(t, packets)
	// PLC: the mixer ran dry first, the same stream is concealed blind.
	plc := newRTPTest(t, packets)
	for i := range testFrames {
		if i == lost {
			require.True(t, plc.dec.Conceal(frameSamples))
			continue
		}
		fec.send(i)
		plc.send(i)
	}
	require.EqualValues(t, 1, fec.dec.Stats().FECFrames)
	require.Len(t, fec.out, len(src))
	require.Len(t, plc.out, len(src))
	cf, cp := recovered(fec.out), recovered(plc.out)
	t.Logf("lost frame correlation: fec=%.3f plc=%.3f", cf, cp)
	require.Greater(t, cf, 0.9)
	require.Greater(t, cf, cp)
}

func TestDecodeRTPGapIntoBufferingMixer(t *testing.T) {
	var (
		out   media.PCM16Sample
		stats mixer.Stats
	)
	m, err := mixer.NewMixer(media.NewPCM16BufferWriter(&out, testRate), rtp.DefFrameDur, 1, mixer.WithStats(&stats))
	require.NoError(t, err)
	inp := m.NewInput()
	m.Stop() // nothing is mixed: the input stays as it is before playback starts
	r := &rtpTest{t: t, pkt: encodePackets(t, loudTone(), 1)}
	r.dec, err = DecodeRTP(inp, 1, logger.GetLogger())
	require.NoError(t, err)
	inp.SetConcealer(r.dec)

	// The input waits for 3 frames: it holds 10 and 11 when 15 arrives after a 3-packet burst.
	r.send(10)
	r.send(11)
	r.send(15)
	require.Zero(t, stats.InputSamplesDropped.Load(), "received audio evicted by the gap fill")
}

func TestDecodeRTPGapDuration(t *testing.T) {
	const ts0 = math.MaxUint32 - 5*frameSamples // the RTP timestamp wraps within the stream
	send := func(r *rtpTest, seq int, ts int, payload []byte) {
		t.Helper()
		h := &prtp.Header{SSRC: 1, SequenceNumber: uint16(seq), Timestamp: uint32(ts0 + ts)}
		require.NoError(t, r.dec.HandleRTP(h, payload))
	}
	t.Run("longer lost packet", func(t *testing.T) {
		r := newRTPTest(t, encodePackets(t, loudTone(), 1))
		for i := range 10 {
			send(r, i, i*frameSamples, r.pkt[i])
		}
		// Packet 10 carried 60 ms: the gap is 3 frames, not the 20 ms of the packet before it.
		send(r, 11, 13*frameSamples, r.pkt[13])
		require.Equal(t, 14*frameSamples, len(r.out))
		require.Zero(t, silentFrames(r.out))
	})
	t.Run("padding only", func(t *testing.T) {
		r := newRTPTest(t, encodePackets(t, loudTone(), 1))
		for i := range 10 {
			send(r, i, i*frameSamples, r.pkt[i])
		}
		// Packet 10 is padding with the timestamp of the last audio: nothing is missing.
		send(r, 10, 9*frameSamples, nil)
		send(r, 11, 10*frameSamples, r.pkt[10])
		require.Equal(t, 11*frameSamples, len(r.out))
		require.Zero(t, r.dec.Stats().PLCFrames+r.dec.Stats().FECFrames)
	})
}
