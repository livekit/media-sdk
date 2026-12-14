// Copyright 2023 LiveKit, Inc.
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

package mixer

import (
	"fmt"
	"testing"
	"time"

	msdk "github.com/livekit/media-sdk"
	"github.com/stretchr/testify/require"
)

const (
	inputBufferMin = DefaultInputBufferFrames/2 + 1
)

func newTestWriter(buf *msdk.PCM16Sample, sampleRate int) msdk.PCM16Writer {
	return &testWriter{
		buf:        buf,
		sampleRate: sampleRate,
	}
}

type testWriter struct {
	buf        *msdk.PCM16Sample
	sampleRate int
}

func (b *testWriter) String() string {
	return fmt.Sprintf("testWriter(%d)", b.sampleRate)
}

func (b *testWriter) SampleRate() int {
	return b.sampleRate
}

func (b *testWriter) Close() error {
	return nil
}

func (b *testWriter) WriteSample(data msdk.PCM16Sample) error {
	*b.buf = data
	return nil
}

type testMixer struct {
	t      testing.TB
	sample msdk.PCM16Sample
	*Mixer
}

func newTestMixer(t testing.TB) *testMixer {
	m := &testMixer{t: t}

	m.Mixer = newMixer(newTestWriter(&m.sample, 8000), 5)
	return m
}

func (m *testMixer) Expect(exp msdk.PCM16Sample, msgAndArgs ...any) {
	m.t.Helper()
	m.mixOnce()
	require.Equal(m.t, exp, m.sample, msgAndArgs...)
}

func WriteSampleN(inp *Input, i int) {
	v := int16(i) * 5
	inp.WriteSample(msdk.PCM16Sample{v + 0, v + 1, v + 2, v + 3, v + 4})
}

func (m *testMixer) ExpectSampleN(i int, msgAndArgs ...any) {
	m.t.Helper()
	m.mixOnce()
	m.CheckSampleN(i, msgAndArgs...)
}

func (m *testMixer) CheckSampleN(i int, msgAndArgs ...any) {
	m.t.Helper()
	v := int16(i) * 5
	require.Equal(m.t, msdk.PCM16Sample{v + 0, v + 1, v + 2, v + 3, v + 4}, m.sample, msgAndArgs...)
}

func TestMixer(t *testing.T) {
	t.Run("no input produces silence", func(t *testing.T) {
		m := newTestMixer(t)
		m.mixOnce()
		m.Expect(msdk.PCM16Sample{0, 0, 0, 0, 0})
	})

	t.Run("one input mixing correctly", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()
		inp.buffering = false

		WriteSampleN(inp, 1)
		m.ExpectSampleN(1)
	})

	t.Run("two inputs mixing correctly", func(t *testing.T) {
		m := newTestMixer(t)
		one := m.NewInput()
		defer one.Close()
		one.buffering = false
		one.WriteSample([]int16{0xE, 0xD, 0xC, 0xB, 0xA})

		two := m.NewInput()
		defer two.Close()
		two.buffering = false
		two.WriteSample([]int16{0xA, 0xB, 0xC, 0xD, 0xE})

		m.Expect(msdk.PCM16Sample{24, 24, 24, 24, 24})

		one.WriteSample([]int16{0x7FFF, 0x1, -0x7FFF, -0x1, 0x0})
		two.WriteSample([]int16{0x1, 0x7FFF, -0x1, -0x7FFF, 0x0})

		m.Expect(msdk.PCM16Sample{0x7FFF, 0x7FFF, -0x7FFF, -0x7FFF, 0x0})
	})

	t.Run("draining produces silence afterwards", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()

		for i := 0; i < DefaultInputBufferFrames; i++ {
			inp.WriteSample([]int16{0, 1, 2, 3, 4})
		}

		for i := 0; i < DefaultInputBufferFrames+3; i++ {
			expected := msdk.PCM16Sample{0, 1, 2, 3, 4}
			if i >= DefaultInputBufferFrames {
				expected = msdk.PCM16Sample{0, 0, 0, 0, 0}
			}
			m.Expect(expected, "i=%d", i)
		}
	})

	t.Run("drops frames on overflow", func(t *testing.T) {
		m := newTestMixer(t)
		input := m.NewInput()
		defer input.Close()

		for i := 0; i < DefaultInputBufferFrames+3; i++ {
			input.WriteSample([]int16{0, 1, 2, 3, 4})
		}

		m.mixOnce()
		require.Equal(t, (DefaultInputBufferFrames-1)*5, input.buf.Len())
	})

	t.Run("buffered initially and after starving", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()

		inp.WriteSample([]int16{10, 11, 12, 13, 14})

		for i := 0; i < inputBufferMin-1; i++ {
			// Mixing produces nothing, because we are buffering the input initially.
			m.Expect(msdk.PCM16Sample{0, 0, 0, 0, 0})
			WriteSampleN(inp, i)
		}

		// Now we should finally receive all our samples, even if no new data is available.
		m.Expect(msdk.PCM16Sample{10, 11, 12, 13, 14})
		for i := 0; i < inputBufferMin-1; i++ {
			m.ExpectSampleN(i)
		}

		// Input is starving, should produce silence again until we buffer enough samples.
		m.Expect(msdk.PCM16Sample{0, 0, 0, 0, 0})
		for i := 0; i < inputBufferMin; i++ {
			m.Expect(msdk.PCM16Sample{0, 0, 0, 0, 0})
			WriteSampleN(inp, i)
		}
		// Data is flowing again after we buffered enough.
		for i := 0; i < inputBufferMin; i++ {
			m.ExpectSampleN(i)
			// Keep writing to see if we can get this data later without gaps.
			WriteSampleN(inp, i*10)
		}
		// Check data that we were writing above.
		for i := 0; i < inputBufferMin; i++ {
			m.ExpectSampleN(i * 10)
		}
	})

	t.Run("catches up after not running for long", func(t *testing.T) {
		step := 20 * time.Millisecond
		m := newTestMixer(t)
		m.tickerDur = step

		inp := m.NewInput()
		defer inp.Close()

		for i := 0; i < DefaultInputBufferFrames; i++ {
			WriteSampleN(inp, i)
		}

		time.Sleep(step)
		m.mixUpdate()
		require.EqualValues(t, 1, m.mixCnt)
		m.CheckSampleN(0)

		const steps = DefaultInputBufferFrames/2 + 1
		time.Sleep(step*steps + step/2)
		m.mixUpdate()
		require.EqualValues(t, 1+steps, m.mixCnt)
		m.CheckSampleN(steps)
	})
}

func TestInputBufferCapacity(t *testing.T) {
	const (
		sampleRate   = 48000
		frameSize    = sampleRate / 50
		packetSize   = 6 * frameSize // one 120 ms opus packet
		raisedFrames = packetSize/frameSize + 1
	)
	packet := make(msdk.PCM16Sample, packetSize)
	for i := range packet {
		packet[i] = int16(i + 1)
	}

	t.Run("raised capacity keeps the whole packet", func(t *testing.T) {
		var sample msdk.PCM16Sample
		m := newMixer(newTestWriter(&sample, sampleRate), frameSize, WithInputBufferCapacity(raisedFrames))
		inp := m.NewInput()

		require.NoError(t, inp.WriteSample(packet))
		require.Zero(t, m.stats.InputSamplesDropped.Load())

		var mixed msdk.PCM16Sample
		for range packetSize / frameSize {
			m.mixOnce()
			mixed = append(mixed, sample...)
		}
		require.Equal(t, packet, mixed)
	})

	t.Run("raised capacity keeps the default start minimum", func(t *testing.T) {
		var sample msdk.PCM16Sample
		m := newMixer(newTestWriter(&sample, sampleRate), frameSize, WithInputBufferCapacity(raisedFrames))
		inp := m.NewInput()

		silence := make(msdk.PCM16Sample, frameSize)
		for range DefaultInputBufferMin - 1 {
			require.NoError(t, inp.WriteSample(packet[:frameSize]))
		}
		m.mixOnce()
		require.Equal(t, silence, sample)

		require.NoError(t, inp.WriteSample(packet[:frameSize]))
		m.mixOnce()
		require.Equal(t, packet[:frameSize], sample)
	})
}

type testConcealer struct {
	inp       *Input
	left      int
	calls     int
	buffering []bool
}

func (c *testConcealer) SetBuffering(buffering bool) {
	c.buffering = append(c.buffering, buffering)
}

func (c *testConcealer) Conceal(samples int) bool {
	c.calls++
	if c.left == 0 {
		return false
	}
	c.left--
	s := make(msdk.PCM16Sample, samples)
	for i := range s {
		s[i] = 7
	}
	_ = c.inp.WriteSample(s)
	return true
}

func TestInputConcealer(t *testing.T) {
	concealed := msdk.PCM16Sample{7, 7, 7, 7, 7}
	silence := msdk.PCM16Sample{0, 0, 0, 0, 0}

	t.Run("dry input plays concealment instead of buffering again", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()
		c := &testConcealer{inp: inp, left: 2}
		inp.SetConcealer(c)
		inp.buffering = false

		WriteSampleN(inp, 1)
		m.ExpectSampleN(1)
		m.Expect(concealed)
		m.Expect(concealed)
		// Data right after a concealed frame plays at once, without waiting to buffer.
		WriteSampleN(inp, 2)
		m.ExpectSampleN(2)
		require.EqualValues(t, 2, m.stats.Concealed.Load())
		require.Zero(t, m.stats.Restarts.Load())
	})

	t.Run("falls back to buffering when the concealer gives up", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()
		c := &testConcealer{inp: inp, left: 1}
		inp.SetConcealer(c)
		inp.buffering = false

		WriteSampleN(inp, 1)
		m.ExpectSampleN(1)
		m.Expect(concealed)
		m.Expect(silence)
		require.EqualValues(t, 1, m.stats.Restarts.Load())
		// Buffering again, as without a concealer: not asked until data plays again.
		m.Expect(silence)
		require.Equal(t, 2, c.calls)
	})

	t.Run("not asked while buffering initially", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()
		c := &testConcealer{inp: inp, left: 5}
		inp.SetConcealer(c)

		m.Expect(silence)
		require.Zero(t, c.calls)
	})

	t.Run("told when the input buffers", func(t *testing.T) {
		m := newTestMixer(t)
		inp := m.NewInput()
		defer inp.Close()
		c := &testConcealer{inp: inp}
		inp.SetConcealer(c)
		require.Equal(t, []bool{true}, c.buffering)

		WriteSampleN(inp, 1)
		WriteSampleN(inp, 2)
		WriteSampleN(inp, 3)
		m.ExpectSampleN(1)
		require.Equal(t, []bool{true, false}, c.buffering)
		m.ExpectSampleN(2)
		m.ExpectSampleN(3)
		m.Expect(silence)
		require.Equal(t, []bool{true, false, true}, c.buffering)
	})
}

func TestStopUnblocksOutputChannel(t *testing.T) {
	var sample msdk.PCM16Sample
	// No start(): nothing drains outchan, as after Stop() ends writer().
	m := newMixer(newTestWriter(&sample, 8000), 5, WithOutputChannel())
	m.mixOnce() // fills the 1-deep channel

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.mixOnce()
	}()
	select {
	case <-done:
		t.Fatal("mixOnce should block on a full output channel")
	case <-time.After(50 * time.Millisecond):
	}

	m.Stop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("mixOnce still blocked after Stop")
	}
}
