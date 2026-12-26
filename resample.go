// Copyright 2024 LiveKit, Inc.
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

package media

import (
	"errors"
	"fmt"
	"os"
	"sync/atomic"
)

var (
	resampleID         atomic.Uint32
	resampleDumpToFile = os.Getenv("LK_DUMP_RESAMPLE") == "true"
)

var DefaultResampleOptions []ResampleOption

// Resample the source sample into the destination sample rate.
// It appends resulting samples to dst and returns the result.
func Resample(dst PCM16Sample, dstSampleRate int, src PCM16Sample, srcSampleRate int, opts ...ResampleOption) PCM16Sample {
	if dstSampleRate == srcSampleRate {
		return append(dst, src...)
	}
	opt := newResampleOptions(opts)
	switch opt.Resampler {
	case ResamplerSpeex:
		return resampleBufferSpeex(dst, dstSampleRate, src, srcSampleRate, &opt)
	case ResamplerBeep:
		return resampleBufferBeep(dst, dstSampleRate, src, srcSampleRate, &opt)
	default:
		return resampleBufferSoxr(dst, dstSampleRate, src, srcSampleRate, &opt)
	}
}

func partialFrameErr(samples int) error {
	if samples == 0 {
		return nil
	}
	return fmt.Errorf("resample: input ended mid-frame, dropping %d samples", samples)
}

var errResamplerClosed = errors.New("resampler is closed")

// One chunk per write, so resampling keeps the caller's framing. Chunk ends come from the running
// input total, so rounding never piles up across writes.
type frameBuffer struct {
	srcRate, dstRate, ch int
	buf                  PCM16Sample
	chunks               []int
	inFrames             int64
	outEnd               int64
}

// Zero means the write's output joins the next chunk.
func (b *frameBuffer) queue(frames int) int {
	b.inFrames += int64(frames)
	end := b.inFrames * int64(b.dstRate) / int64(b.srcRate) * int64(b.ch)
	sz := int(end - b.outEnd)
	b.outEnd = end
	if sz > 0 {
		b.chunks = append(b.chunks, sz)
	}
	return sz
}

func (b *frameBuffer) flush(w PCM16Writer) error {
	var last error
	rest, n := b.buf, 0
	for n < len(b.chunks) && len(rest) >= b.chunks[n] {
		if err := w.WriteSample(rest[:b.chunks[n]]); err != nil {
			last = err
		}
		rest = rest[b.chunks[n]:]
		n++
	}
	b.buf = b.buf[:copy(b.buf, rest)]
	b.chunks = b.chunks[:copy(b.chunks, b.chunks[n:])]
	return last
}

// soxr rounds its total to nearest, so the last chunk absorbs output the queue did not account for.
// With no chunk left, as when beep rounds up or speex pushes out its delay, the remainder goes out alone.
func (b *frameBuffer) drain(w PCM16Writer) error {
	var last error
	rest := b.buf
	for len(rest) > 0 {
		sz := len(rest)
		if len(b.chunks) > 1 {
			sz = min(sz, b.chunks[0])
		}
		if len(b.chunks) > 0 {
			b.chunks = b.chunks[1:]
		}
		if err := w.WriteSample(rest[:sz]); err != nil {
			last = err
		}
		rest = rest[sz:]
	}
	b.buf, b.chunks = b.buf[:0], nil
	return last
}

// Resampler is the algorithm behind Resample and ResampleWriter.
// Without cgo, soxr and speex fall back to beep.
type Resampler int

const (
	// ResamplerSoxr is libsoxr at low quality. It answers in DFT blocks, so a stream lags by 20-60 ms.
	ResamplerSoxr Resampler = iota
	// ResamplerSpeex is the speexdsp resampler. It answers every write in full, behind a fixed delay
	// set by WithSpeexQuality: at the default, 10 ms at 8 kHz, or 5 ms between 16 and 48 kHz.
	ResamplerSpeex
	// ResamplerBeep is a pure Go resampler whose output does not depend on the build.
	ResamplerBeep
)

func (r Resampler) String() string {
	switch r {
	case ResamplerSoxr:
		return "soxr"
	case ResamplerSpeex:
		return "speex"
	case ResamplerBeep:
		return "beep"
	}
	return fmt.Sprintf("Resampler(%d)", int(r))
}

type ResampleOption func(opts *resampleOptions)

func newResampleOptions(opts []ResampleOption) resampleOptions {
	opt := resampleOptions{Channels: 1, SpeexQuality: 8}
	for _, o := range DefaultResampleOptions {
		o(&opt)
	}
	for _, o := range opts {
		o(&opt)
	}
	return opt
}

// WithResampleChannels sets how many channels the samples interleave. The default is mono.
func WithResampleChannels(channels int) ResampleOption {
	if channels < 1 {
		panic(fmt.Errorf("resample: invalid channel count: %d", channels))
	}
	return func(opts *resampleOptions) {
		opts.Channels = channels
	}
}

// WithResampler picks the algorithm. The default is soxr.
func WithResampler(r Resampler) ResampleOption {
	switch r {
	case ResamplerSoxr, ResamplerSpeex, ResamplerBeep:
	default:
		panic(fmt.Errorf("resample: unknown resampler: %v", r))
	}
	return func(opts *resampleOptions) {
		opts.Resampler = r
	}
}

// WithSpeexQuality sets speex's quality, 0-10; other resamplers ignore it. The default, 8, is flat to
// 0.96 of Nyquist behind 10 ms of delay at 8 kHz. 5 costs about half the CPU and half the delay, but droops
// 1.8 dB at 0.9 of Nyquist. 10 doubles the CPU of 8 for SNR beyond what anyone hears.
func WithSpeexQuality(q int) ResampleOption {
	if q < 0 || q > 10 {
		panic(fmt.Errorf("resample: invalid speex quality: %d", q))
	}
	return func(opts *resampleOptions) {
		opts.SpeexQuality = q
	}
}

// Deprecated: use WithResampler(ResamplerBeep), or WithResampler(ResamplerSoxr) for false.
func WithPredictableResample(enable bool) ResampleOption {
	if enable {
		return WithResampler(ResamplerBeep)
	}
	return WithResampler(ResamplerSoxr)
}

func WithResampleDump(inputName, outputName string) ResampleOption {
	return func(opts *resampleOptions) {
		opts.DumpInput = inputName
		opts.DumpOutput = outputName
	}
}

type resampleOptions struct {
	Channels     int
	Resampler    Resampler
	SpeexQuality int
	DumpInput    string
	DumpOutput   string
}

// ResampleWriter returns a new writer that expects samples of a given sample rate
// and resamples then for the destination writer.
func ResampleWriter(w PCM16Writer, sampleRate int, opts ...ResampleOption) (w2 PCM16Writer) {
	srcRate := sampleRate
	dstRate := w.SampleRate()
	if dstRate == srcRate {
		return w
	}
	opt := newResampleOptions(opts)

	if resampleDumpToFile {
		id := resampleID.Add(1)
		pref := fmt.Sprintf("sip_resample_%d", id)
		opt.DumpInput = pref + "_in"
		opt.DumpOutput = pref + "_out"
	}
	if file := opt.DumpOutput; file != "" {
		w = DumpWriterPCM16(file, w)
	}
	if file := opt.DumpInput; file != "" {
		defer func() {
			w2 = DumpWriterPCM16(file, w2)
		}()
	}
	switch opt.Resampler {
	case ResamplerSpeex:
		return newResampleWriterSpeex(w, sampleRate, &opt)
	case ResamplerBeep:
		return newResampleWriterBeep(w, sampleRate, &opt)
	default:
		return newResampleWriterSoxr(w, sampleRate, &opt)
	}
}
