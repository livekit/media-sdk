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
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	prtp "github.com/pion/rtp"

	"github.com/livekit/protocol/logger"

	"github.com/livekit/media-sdk"
)

const (
	// MaxConcealment caps the audio made up for one gap. A longer outage plays as silence, as without concealment.
	MaxConcealment = 120 * time.Millisecond
	// Packets this far behind the expected one are late (their time has passed); further back is a sequence restart.
	maxLatePackets = 100
	// Opus RTP timestamps always count at 48 kHz, whatever the decoded rate (RFC 7587).
	rtpClockRate = 48000
)

// DecodeRTP is Decode for an RTP stream. It follows sequence numbers, so it can conceal lost packets
// instead of playing them as silence:
//   - when a mixer input runs dry, it calls Conceal and gets Opus PLC for the missing frame;
//   - when the packet after a gap arrives before the gap was played, the gap is filled right away:
//     with the in-band FEC that packet carries for the frame just before it, and PLC for the rest.
//     The RTP timestamps give the length of the gap. It is not filled while the mixer input is buffering:
//     nothing plays yet, so it would only add delay and push out audio already received.
//
// A packet that arrives after its frame was concealed is dropped.
func DecodeRTP(w media.PCM16Writer, channels int, logger logger.Logger) (*RTPDecoder, error) {
	dw, err := Decode(w, channels, logger)
	if err != nil {
		return nil, err
	}
	d := dw.(*decoder)
	return &RTPDecoder{
		d:          d,
		maxConceal: int(time.Duration(w.SampleRate()) * MaxConcealment / time.Second),
	}, nil
}

type RTPDecoder struct {
	// Conceal runs on the mixer goroutine, HandleRTP on the track's.
	mu sync.Mutex
	d  *decoder

	// Set by the mixer, outside mu.
	buffering atomic.Bool

	started bool
	ssrc    uint32
	nextSeq uint16
	// RTP timestamp where the audio of the last decoded packet ends.
	nextTs uint32
	// Samples per channel of the last decoded packet: the size of a lost one.
	frameSize int
	// Samples per channel made up since the last packet, and the cap.
	concealed  int
	maxConceal int

	stats ConcealStats
}

type ConcealStats struct {
	// Frames made up by PLC, when the mixer ran dry or at the packet after a gap.
	PLCFrames uint64
	// Frames recovered from the in-band FEC of the next packet.
	FECFrames uint64
	// Packets dropped because their frame was already concealed or played.
	LatePackets uint64
}

func (d *RTPDecoder) String() string {
	return fmt.Sprintf("OPUS(decode RTP) -> %s", d.d.w)
}

func (d *RTPDecoder) SampleRate() int {
	return d.d.SampleRate()
}

func (d *RTPDecoder) Stats() ConcealStats {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stats
}

func (d *RTPDecoder) HandleRTP(h *prtp.Header, payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started && h.SSRC == d.ssrc {
		diff := int(int16(h.SequenceNumber - d.nextSeq))
		switch {
		case diff < 0 && diff >= -maxLatePackets:
			d.stats.LatePackets++
			return nil
		case diff > 0 && !d.buffering.Load():
			// Wrap-safe; padding-only packets take sequence numbers but no time.
			missing := int(int32(h.Timestamp-d.nextTs)) * d.d.SampleRate() / rtpClockRate
			d.fillGap(missing-d.concealed, payload)
		}
	}
	d.started = true
	d.ssrc = h.SSRC
	d.nextSeq = h.SequenceNumber + 1
	d.nextTs = h.Timestamp
	d.concealed = 0
	if err := d.d.WriteSample(payload); err != nil {
		return err
	}
	if n, err := d.d.dec.LastPacketDuration(); err == nil && n > 0 {
		d.frameSize = n
		d.nextTs += uint32(n * rtpClockRate / d.d.SampleRate())
	}
	return nil
}

// Conceal implements mixer.Concealer.
func (d *RTPDecoder) Conceal(samples int) bool {
	// Never wait for the track goroutine: the mixer would stall every input. A busy decoder is about to write anyway.
	if !d.mu.TryLock() {
		return false
	}
	defer d.mu.Unlock()
	if !d.started || d.concealed+samples > d.maxConceal || !validFrame(samples, d.d.SampleRate()) {
		return false
	}
	if err := d.plc(samples); err != nil {
		d.d.logger.Debugw("opus concealment failed", "error", err)
		return false
	}
	d.concealed += samples
	return true
}

// SetBuffering implements mixer.Concealer.
func (d *RTPDecoder) SetBuffering(buffering bool) {
	d.buffering.Store(buffering)
}

// fillGap makes up the samples lost before next that the mixer has not concealed yet.
func (d *RTPDecoder) fillGap(samples int, next []byte) {
	samples = min(samples, d.maxConceal-d.concealed)
	samples -= samples % (d.d.SampleRate() / 400) // libopus conceals in 2.5 ms steps
	if samples <= 0 {
		return
	}
	// FEC recovers only the frame just before next. When the gap is capped, the frames dropped are the
	// middle ones, so the FEC frame still leads into next.
	fec := min(samples, d.frameSize)
	if plc := samples - fec; plc > 0 {
		if err := d.plc(plc); err != nil {
			d.d.logger.Debugw("opus concealment failed", "error", err)
			return
		}
	}
	n := fec * d.d.channels
	buf := d.d.buf[:n:n]
	// Without LBRR data in next, libopus falls back to PLC.
	if err := d.d.dec.DecodeFEC(next, buf); err != nil {
		d.d.logger.Debugw("opus fec decoding failed", "error", err)
		return
	}
	d.stats.FECFrames++
	_ = d.d.w.WriteSample(buf)
}

func (d *RTPDecoder) plc(samples int) error {
	// libopus makes up exactly the capacity of the buffer.
	n := samples * d.d.channels
	buf := d.d.buf[:n:n]
	if err := d.d.dec.DecodePLC(buf); err != nil {
		return err
	}
	d.stats.PLCFrames++
	return d.d.w.WriteSample(buf)
}

func validFrame(samples, sampleRate int) bool {
	return samples > 0 && samples%(sampleRate/400) == 0
}

func (d *RTPDecoder) Close() error {
	return d.d.Close()
}
