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

package amrwb

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/livekit/amrwb-cgo"

	"github.com/livekit/media-sdk"
)

const (
	SDPNameOnly    = "AMR-WB"
	SDPNameAndRate = SDPNameOnly + "/16000"
	SDPName        = SDPNameAndRate // Deprecated: use SDPNameOnly or SDPNameAndRate
	SampleRate     = 16000
)

type Format = amrwb.Format

const (
	Storage               = amrwb.Storage
	RTPBandwidthEfficient = amrwb.RTPBandwidthEfficient
	RTPOctetAligned       = amrwb.RTPOctetAligned
)

func init() {
	info := media.CodecTypeInfo{
		Name:        SDPNameOnly,
		Kind:        media.Audio,
		RTPIsStatic: false,
		Priority:    -4,
		FileExt:     "amrwb",
	}
	media.RegisterCodec(media.NewCodec(info, nil, func(c media.CodecConfig) (media.CodecInfo, media.CreateFunc, bool) {
		if c.Channels != 0 && c.Channels != 1 {
			return media.CodecInfo{}, nil, false
		}
		if c.SampleRate == 0 {
			c.SampleRate = SampleRate
		}
		if c.SampleRate != SampleRate {
			return media.CodecInfo{}, nil, false
		}
		const (
			paramOctetAlign           = "octet-align"
			paramModeSet              = "mode-set"
			paramCRC                  = "crc"
			paramRobustSorting        = "robust-sorting"
			paramInterleaving         = "interleaving"
			paramMaxRed               = "max-red"
			paramModeChangeCapability = "mode-change-capability"
			paramModeChangePeriod     = "mode-change-period"
		)
		var (
			format   = RTPBandwidthEfficient
			mode     = amrwb.Best
			accepted media.CodecParams
		)

		// Parameter names in a=fmtp are case-insensitive (RFC 4867 8.3.3)
		// and the SDP parser preserves the offered spelling, so every
		// lookup below must match case-insensitively.
		getFold := func(key string) (string, bool) {
			for _, p := range c.Params {
				if strings.EqualFold(p.Key, key) {
					return p.Val, true
				}
			}
			return "", false
		}
		anyFold := func(key string, match func(v string) bool) bool {
			for _, p := range c.Params {
				if strings.EqualFold(p.Key, key) && match(p.Val) {
					return true
				}
			}
			return false
		}

		// Select between bandwidth-efficient format (bit packing) and octet-aligned modes (align with pad bits).
		switch v, _ := getFold(paramOctetAlign); v {
		case "", "0":
			accepted.Add(paramOctetAlign, "0")
		case "1":
			format = RTPOctetAligned
			accepted.Add(paramOctetAlign, "1")
		default:
			return media.CodecInfo{}, nil, false
		}

		// CRC, robust sorting and interleaving change the payload format or
		// frame order, and none of them is implemented. RFC 4867 8.3.1
		// requires the answer to return these transport parameters
		// unmodified or remove the payload type, so offers enabling them
		// must be rejected instead of answered with a different
		// configuration. An explicit 0 on crc or robust-sorting restates
		// the disabled default and is accepted (and echoed below).
		// Interleaving is different: its presence, not its value, selects
		// the interleaved transport and its value is a group size with no
		// "off" spelling (RFC 4867 8.2), so any offered interleaving —
		// including 0 — must be rejected.
		for _, key := range []string{paramCRC, paramRobustSorting} {
			if anyFold(key, func(v string) bool { return v != "" && v != "0" }) {
				return media.CodecInfo{}, nil, false
			}
		}
		if _, ok := getFold(paramInterleaving); ok {
			return media.CodecInfo{}, nil, false
		}
		// RFC 4867 8.3.1: the answer must return offered transport
		// parameters unmodified, including an explicit disabled 0.
		for _, key := range []string{paramCRC, paramRobustSorting} {
			if v, ok := getFold(key); ok && v != "" {
				accepted.Add(key, v)
			}
		}

		// Pick the best mode the peer can support.
		// TODO: we should probably change the priority of the codec based on this as well
		maxMode := -1
		var offeredModeSet string
		if v, ok := getFold(paramModeSet); ok {
			offeredModeSet = v
			for s := range strings.SplitSeq(v, ",") {
				if s == "" {
					continue
				}
				m, err := strconv.Atoi(s)
				if err != nil {
					return media.CodecInfo{}, nil, false
				}
				maxMode = max(m, maxMode)
			}
		}
		if maxMode >= 0 {
			mode = amrwb.Mode(maxMode)
			// RFC 4867 8.3.1 requires an offered mode-set to be returned
			// unmodified, even when the encoder chooses one mode within it.
			accepted.Add(paramModeSet, offeredModeSet)
		} else {
			accepted.Add(paramModeSet, strconv.Itoa(int(mode)))
		}

		// max-red declares the redundancy its sender will use, and the
		// answer is RECOMMENDED to keep the offered limitation (RFC 4867
		// 8.3.1). The encoder never sends redundancy, so any offered limit
		// holds; a malformed value is dropped instead of echoed.
		if v, ok := getFold(paramMaxRed); ok {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 65535 {
				accepted.Add(paramMaxRed, v)
			}
		}

		// The mode-change parameters are declarative: each describes the
		// entity that includes them (RFC 4867 8.3.1), so the answer cannot
		// echo the offerer's values. mode-change-period and
		// mode-change-neighbor in an answer would demand receive
		// restrictions this implementation does not have, so they stay
		// out. mode-change-capability in an answer describes this encoder:
		// it transmits with a single fixed mode, never performs a mode
		// change and therefore always meets a mode-change-period of 2 —
		// capability 2. Omitting the parameter would default to capability
		// 1 (RFC 4867 8.2) and deny that, so whenever the offer brings up
		// mode-change negotiation, answer with the local capability.
		_, hasPeriod := getFold(paramModeChangePeriod)
		_, hasCapability := getFold(paramModeChangeCapability)
		if hasPeriod || hasCapability {
			accepted.Add(paramModeChangeCapability, "2")
		}

		info := media.CodecInfo{CodecTypeInfo: info, CodecConfig: c}
		info.Params = accepted
		create := media.NewAudioCodecFunc(info, func(w media.PCM16Writer) media.WriteCloser[Sample] {
			return Decode(w, format)
		}, func(w media.WriteCloser[Sample]) media.PCM16Writer {
			return EncodeWith(w, format, mode)
		})
		return info, create, true
	}))
}

type Sample []byte

func (s Sample) Size() int {
	return len(s)
}

func (s Sample) CopyTo(dst []byte) (int, error) {
	if len(dst) < len(s) {
		return 0, io.ErrShortBuffer
	}
	n := copy(dst, s)
	return n, nil
}

type Writer = media.WriteCloser[Sample]

func Decode(w media.PCM16Writer, format amrwb.Format) Writer {
	if w.SampleRate() != SampleRate {
		w = media.ResampleWriter(w, SampleRate)
	}
	return &Decoder{
		w: w,
		d: amrwb.NewDecoder(format),
	}
}

type Decoder struct {
	w     media.PCM16Writer
	d     *amrwb.Decoder
	frame amrwb.PCMFrame
	buf   media.PCM16Sample
}

func (d *Decoder) String() string {
	return fmt.Sprintf("AMR-WB(decode) -> %s", d.w)
}

func (d *Decoder) SampleRate() int {
	return SampleRate
}

func (d *Decoder) Close() error {
	d.d.Close()
	return d.w.Close()
}

func (d *Decoder) WriteSample(in Sample) error {
	d.buf = d.buf[:0]
	var blockErr error
	for len(in) > 0 {
		n, err := d.d.Decode(&d.frame, in)
		if err != nil {
			blockErr = err
			break
		}
		in = in[n:]
		d.buf = append(d.buf, d.frame[:]...)
	}
	if len(d.buf) != 0 {
		if err := d.w.WriteSample(d.buf); err != nil {
			return err
		}
	}
	return blockErr
}

func Encode(w Writer, format amrwb.Format) media.PCM16Writer {
	return EncodeWith(w, format, amrwb.Best)
}

func EncodeWith(w Writer, format amrwb.Format, mode amrwb.Mode) media.PCM16Writer {
	if w.SampleRate() != SampleRate {
		panic("unsupported sample rate")
	}
	return &Encoder{
		w: w,
		e: amrwb.NewEncoder(format, mode),
	}
}

type Encoder struct {
	w    Writer
	e    *amrwb.Encoder
	buf  []byte
	done bool
}

func (e *Encoder) String() string {
	return fmt.Sprintf("AMR-WB(encode) -> %s", e.w)
}

func (e *Encoder) SampleRate() int {
	return SampleRate
}

func (e *Encoder) Close() error {
	e.e.Close()
	return e.w.Close()
}

func (e *Encoder) WriteSample(in media.PCM16Sample) error {
	if len(in) == 0 {
		return nil
	}
	var blockErr error
	if e.done {
		// We zero-padded previous frame, but we still got data after that.
		// The stream must be normalized with FullFrames by the caller instead.
		blockErr = errors.New("amrwb: writing frame after a short previous frame")
	}
	e.buf = e.buf[:0]
	for len(in) > 0 {
		const n = amrwb.PCMFrameSize
		if len(in) < n {
			// Zero pad, it's okay for the last frame only.
			// We'll return the error if we get another frame after this.
			e.done = true
			var buf amrwb.PCMFrame
			copy(buf[:], in)
			in = buf[:]
		}
		frame := (*amrwb.PCMFrame)(in[:n])
		in = in[n:]
		e.buf = e.e.Encode(e.buf, frame)
	}
	if len(e.buf) != 0 {
		if err := e.w.WriteSample(e.buf); err != nil {
			return err
		}
	}
	return blockErr
}
