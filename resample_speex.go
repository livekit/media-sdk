//go:build cgo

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

package media

/*
#cgo pkg-config: speexdsp
#include <speex/speex_resampler.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"
)

// One-shot output lines up with the input: the filter delay is skipped at the start and pushed out at the end.
func resampleBufferSpeex(dst PCM16Sample, dstSampleRate int, src PCM16Sample, srcSampleRate int, opts *resampleOptions) PCM16Sample {
	r, err := newSpeex(dstSampleRate, srcSampleRate, opts.Channels, opts.SpeexQuality)
	if err != nil {
		panic(err)
	}
	defer r.Close()
	r.skipZeros()
	// Speex writes into dst's spare capacity while it reads src, so they must not share memory.
	if overlaps(dst[len(dst):cap(dst)], src) {
		src = slices.Clone(src)
	}
	frames := len(src) / r.channels
	want := len(dst) + (frames*dstSampleRate+srcSampleRate/2)/srcSampleRate*r.channels
	dst, err = r.process(dst, src[:frames*r.channels], frames)
	for err == nil && len(dst) < want {
		dst, err = r.process(dst, nil, r.inputLatency())
	}
	if err != nil {
		panic(err)
	}
	return dst[:want]
}

func overlaps(a, b PCM16Sample) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	a0, b0 := uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&b[0]))
	size := unsafe.Sizeof(a[0])
	return a0 < b0+uintptr(len(b))*size && b0 < a0+uintptr(len(a))*size
}

func newResampleWriterSpeex(w WriteCloser[PCM16Sample], sampleRate int, opts *resampleOptions) WriteCloser[PCM16Sample] {
	srcRate := sampleRate
	dstRate := w.SampleRate()
	r, err := newSpeex(dstRate, srcRate, opts.Channels, opts.SpeexQuality)
	if err != nil {
		panic(err)
	}
	return &resampleWriterSpeex{
		w:       w,
		r:       r,
		srcRate: srcRate,
		dstRate: dstRate,
		out:     frameBuffer{srcRate: srcRate, dstRate: dstRate, ch: opts.Channels},
	}
}

// Speex emits ceil(input*ratio) frames per write and the queue counts floor, so every chunk goes out on
// the write that made it, carrying at most a frame to the next. The stream runs behind by the filter delay,
// which Close pushes out in whole chunks.
type resampleWriterSpeex struct {
	mu      sync.Mutex
	w       WriteCloser[PCM16Sample]
	r       *speexResampler
	srcRate int
	dstRate int
	out     frameBuffer
	// Speex takes whole frames, so a write ending mid-frame leaves its tail here for the next write.
	partial PCM16Sample
	// Output samples of the last write that made a chunk; Close pads the tail to whole chunks of this size.
	lastChunk int
}

func (w *resampleWriterSpeex) String() string {
	return fmt.Sprintf("Resample(%d->%d) -> %s", w.srcRate, w.dstRate, w.w.String())
}

func (w *resampleWriterSpeex) SampleRate() int {
	return w.srcRate
}

func (w *resampleWriterSpeex) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.r.done.Load() {
		return errResamplerClosed
	}
	err := w.pushTail()
	_ = w.r.Close()
	return errors.Join(err, partialFrameErr(len(w.partial)), w.w.Close())
}

// pushTail pushes out the filter delay, padded with silence to whole frames of the last write's size,
// so the tail keeps the caller's framing. A stream too short to make a frame has no framing to keep,
// so its tail goes out as it is.
func (w *resampleWriterSpeex) pushTail() error {
	if w.out.inFrames == 0 {
		return nil
	}
	ch := w.r.channels
	buf, err := w.r.process(w.out.buf, nil, w.r.inputLatency())
	if frame := w.lastChunk; frame > 0 {
		need := (len(buf) + frame - 1) / frame * frame
		for err == nil && len(buf) < need {
			buf, err = w.r.process(buf, nil, (need-len(buf))/ch*w.srcRate/w.dstRate+1)
		}
		if err == nil {
			buf = buf[:need]
			for range need / frame {
				w.out.chunks = append(w.out.chunks, frame)
			}
		}
	}
	w.out.buf = buf
	if err != nil {
		return err
	}
	return w.out.drain(w.w)
}

func (w *resampleWriterSpeex) WriteSample(data PCM16Sample) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.r.done.Load() {
		return errResamplerClosed
	}
	if len(w.partial) != 0 {
		data = append(slices.Clip(w.partial), data...)
	}
	ch := w.r.channels
	whole := len(data) - len(data)%ch
	w.partial = append(w.partial[:0], data[whole:]...)
	frames := whole / ch
	if frames == 0 {
		return nil
	}
	var err error
	w.out.buf, err = w.r.process(w.out.buf, data[:whole], frames)
	if err != nil {
		return err
	}
	if sz := w.out.queue(frames); sz > 0 {
		w.lastChunk = sz
	}
	return w.out.flush(w.w)
}

type speexResampler struct {
	ptr      *C.SpeexResamplerState
	srcRate  int
	dstRate  int
	channels int
	done     *atomic.Bool
	// Speex writes these through pointers; locals would move to the heap on every call.
	inLen, outLen C.spx_uint32_t
}

func speexErr(e C.int) error {
	if e == C.RESAMPLER_ERR_SUCCESS {
		return nil
	}
	return fmt.Errorf("speex resampler: %s", C.GoString(C.speex_resampler_strerror(e)))
}

func newSpeex(dstRate, srcRate, channels, quality int) (*speexResampler, error) {
	var e C.int
	p := C.speex_resampler_init(C.spx_uint32_t(channels), C.spx_uint32_t(srcRate), C.spx_uint32_t(dstRate), C.int(quality), &e)
	if p == nil {
		return nil, speexErr(e)
	}
	// Shared with the cleanup, so Close and the cleanup never both destroy the state.
	done := new(atomic.Bool)
	r := &speexResampler{
		ptr:      p,
		srcRate:  srcRate,
		dstRate:  dstRate,
		channels: channels,
		done:     done,
	}
	runtime.AddCleanup(r, func(p *C.SpeexResamplerState) {
		speexCleanup(done, p)
	}, p)
	return r, nil
}

func speexCleanup(done *atomic.Bool, p *C.SpeexResamplerState) {
	if done.CompareAndSwap(false, true) {
		C.speex_resampler_destroy(p)
	}
}

func (r *speexResampler) Close() error {
	if r.ptr == nil {
		return nil
	}
	speexCleanup(r.done, r.ptr)
	r.ptr = nil
	return nil
}

func (r *speexResampler) skipZeros() {
	C.speex_resampler_skip_zeros(r.ptr)
}

// inputLatency is the filter delay in input frames.
func (r *speexResampler) inputLatency() int {
	return int(C.speex_resampler_get_input_latency(r.ptr))
}

// process resamples frames of interleaved input, or of silence when in is nil.
func (r *speexResampler) process(out, in PCM16Sample, frames int) (PCM16Sample, error) {
	if r.ptr == nil || r.done.Load() {
		return out, errResamplerClosed
	}
	ch := r.channels
	for frames > 0 {
		// Speex yields at most ceil(frames*ratio) frames, plus one for the phase it carries over.
		n := (frames*r.dstRate+r.srcRate-1)/r.srcRate + 1
		out = slices.Grow(out, n*ch)
		dst := out[len(out) : len(out)+n*ch]
		var src *C.spx_int16_t
		if in != nil {
			src = (*C.spx_int16_t)(unsafe.Pointer(&in[0]))
		}
		r.inLen, r.outLen = C.spx_uint32_t(frames), C.spx_uint32_t(n)
		e := C.speex_resampler_process_interleaved_int(r.ptr, src, &r.inLen, (*C.spx_int16_t)(unsafe.Pointer(&dst[0])), &r.outLen)
		if err := speexErr(e); err != nil {
			return out, err
		}
		out = out[:len(out)+int(r.outLen)*ch]
		if r.inLen == 0 {
			return out, errors.New("speex resampler: no input consumed")
		}
		frames -= int(r.inLen)
		if in != nil {
			in = in[int(r.inLen)*ch:]
		}
	}
	return out, nil
}
