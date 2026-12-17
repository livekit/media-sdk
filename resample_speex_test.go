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

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

var speexQualities = []int{5, 8}

// speex runs under every call's audio, so its cgo out-parameters must not move to the heap on each call.
// This skips the writer because CI swaps its mutex for go-deadlock's, which allocates on Lock.
func TestSpeexDoesNotAllocate(t *testing.T) {
	for _, q := range speexQualities {
		t.Run(fmt.Sprintf("q%d", q), func(t *testing.T) {
			w := newResampleWriterSpeex(&chunkCounter{}, 8000, &resampleOptions{Channels: 1, SpeexQuality: q}).(*resampleWriterSpeex)
			frame := make(PCM16Sample, 160)
			var out PCM16Sample
			require.Zero(t, testing.AllocsPerRun(100, func() { out, _ = w.r.process(out[:0], frame, len(frame)) }))
		})
	}
}

// Lower quality means a shorter filter, so a shorter delay.
func TestSpeexQualitySetsDelay(t *testing.T) {
	delay := func(opts ...ResampleOption) int {
		w := ResampleWriter(NewPCM16BufferWriter(new(PCM16Sample), 48000), 8000, append(opts, WithResampler(ResamplerSpeex))...)
		defer w.Close()
		return w.(*resampleWriterSpeex).r.inputLatency()
	}
	q5, q8 := delay(WithSpeexQuality(5)), delay(WithSpeexQuality(8))
	require.Less(t, q5, q8)
	require.Equal(t, q8, delay(), "the default is not quality 8")
}

func TestSpeexQualityRejectsOutOfRange(t *testing.T) {
	for _, q := range []int{-1, 11} {
		require.PanicsWithError(t, fmt.Sprintf("resample: invalid speex quality: %d", q), func() { WithSpeexQuality(q) })
	}
}

// Unlike soxr, speex holds nothing back: the first write already comes out whole.
func TestSpeexWriterAnswersEveryWrite(t *testing.T) {
	for _, rates := range [][2]int{{8000, 48000}, {48000, 8000}, {16000, 48000}, {48000, 16000}} {
		srcRate, dstRate := rates[0], rates[1]
		for _, q := range speexQualities {
			t.Run(fmt.Sprintf("%d-%d/q%d", srcRate, dstRate, q), func(t *testing.T) {
				var chunks []PCM16Sample
				w := ResampleWriter(NewPCM16FrameWriter(&chunks, dstRate), srcRate, WithResampler(ResamplerSpeex), WithSpeexQuality(q))
				for i := range DefFramesPerSec {
					require.NoError(t, w.WriteSample(make(PCM16Sample, srcRate/DefFramesPerSec)))
					require.Len(t, chunks, i+1, "write %d", i)
					require.Len(t, chunks[i], dstRate/DefFramesPerSec, "write %d", i)
				}
				require.NoError(t, w.Close())
				require.Len(t, chunks[len(chunks)-1], dstRate/DefFramesPerSec, "close emitted a partial frame")
			})
		}
	}
}

// The one-shot path skips the filter delay, so an impulse comes out where it went in.
func TestSpeexBufferHasNoDelay(t *testing.T) {
	for _, rates := range [][2]int{{8000, 48000}, {48000, 8000}, {16000, 48000}, {48000, 16000}} {
		srcRate, dstRate := rates[0], rates[1]
		for _, q := range speexQualities {
			t.Run(fmt.Sprintf("%d-%d/q%d", srcRate, dstRate, q), func(t *testing.T) {
				src := make(PCM16Sample, srcRate)
				src[srcRate/2] = 30000
				out := Resample(nil, dstRate, src, srcRate, WithResampler(ResamplerSpeex), WithSpeexQuality(q))
				require.Len(t, out, dstRate)
				peak := 0
				for i, v := range out {
					if v > out[peak] {
						peak = i
					}
				}
				require.InDelta(t, dstRate/2, peak, 1)
			})
		}
	}
}
