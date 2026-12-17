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

func TestSpeexWriterDoesNotAllocate(t *testing.T) {
	w := newResampleWriterSpeex(&chunkCounter{}, 8000, &resampleOptions{Channels: 1})
	frame := make(PCM16Sample, 160)
	require.Zero(t, testing.AllocsPerRun(100, func() { _ = w.WriteSample(frame) }))
}

// Unlike soxr, speex holds nothing back: the first write already comes out whole.
func TestSpeexWriterAnswersEveryWrite(t *testing.T) {
	for _, rates := range [][2]int{{8000, 48000}, {48000, 8000}, {16000, 48000}, {48000, 16000}} {
		srcRate, dstRate := rates[0], rates[1]
		t.Run(fmt.Sprintf("%d-%d", srcRate, dstRate), func(t *testing.T) {
			var chunks []PCM16Sample
			w := ResampleWriter(NewPCM16FrameWriter(&chunks, dstRate), srcRate, WithResampler(ResamplerSpeex))
			for i := range DefFramesPerSec {
				require.NoError(t, w.WriteSample(make(PCM16Sample, srcRate/DefFramesPerSec)))
				require.Len(t, chunks, i+1, "write %d", i)
				require.Len(t, chunks[i], dstRate/DefFramesPerSec, "write %d", i)
			}
			require.NoError(t, w.Close())
		})
	}
}

// The one-shot path skips the filter delay, so an impulse comes out where it went in.
func TestSpeexBufferHasNoDelay(t *testing.T) {
	for _, rates := range [][2]int{{8000, 48000}, {48000, 8000}, {16000, 48000}, {48000, 16000}} {
		srcRate, dstRate := rates[0], rates[1]
		t.Run(fmt.Sprintf("%d-%d", srcRate, dstRate), func(t *testing.T) {
			src := make(PCM16Sample, srcRate)
			src[srcRate/2] = 30000
			out := Resample(nil, dstRate, src, srcRate, WithResampler(ResamplerSpeex))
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
