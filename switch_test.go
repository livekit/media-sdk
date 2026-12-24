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
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// lateWriter is slow to write, and records writes that end after Close.
type lateWriter struct {
	closed, late atomic.Bool
}

func (w *lateWriter) String() string  { return "lateWriter" }
func (w *lateWriter) SampleRate() int { return 8000 }
func (w *lateWriter) Close() error {
	w.closed.Store(true)
	return nil
}
func (w *lateWriter) WriteSample(PCM16Sample) error {
	time.Sleep(20 * time.Millisecond)
	if w.closed.Load() {
		w.late.Store(true)
	}
	return nil
}

func TestSwitchSwapWaitsForWrite(t *testing.T) {
	s := NewWriteCloserSwitch[PCM16Sample](8000)
	w := &lateWriter{}
	s.Swap(w)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.WriteSample(PCM16Sample{0})
	}()
	time.Sleep(5 * time.Millisecond) // the write is in progress
	require.NoError(t, s.Swap(nil).Close())
	<-done
	require.False(t, w.late.Load(), "write ended after Swap returned the writer")
}
