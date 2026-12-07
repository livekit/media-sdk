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

package srtp

import (
	"crypto/rand"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	prtp "github.com/pion/rtp"
	"github.com/pion/srtp/v3"
	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/logger"

	"github.com/livekit/media-sdk/rtp"
)

const testTimeout = 5 * time.Second

// newTestConfigs returns matching SRTP configs for the two ends of a connection.
func newTestConfigs(t *testing.T) (a, b *Config) {
	t.Helper()
	newKey := func(n int) []byte {
		key := make([]byte, n)
		_, err := rand.Read(key)
		require.NoError(t, err)
		return key
	}
	aKey, aSalt := newKey(16), newKey(14)
	bKey, bSalt := newKey(16), newKey(14)
	a = &Config{
		Profile: srtp.ProtectionProfileAes128CmHmacSha1_80,
		Keys: SessionKeys{
			LocalMasterKey: aKey, LocalMasterSalt: aSalt,
			RemoteMasterKey: bKey, RemoteMasterSalt: bSalt,
		},
	}
	b = &Config{
		Profile: srtp.ProtectionProfileAes128CmHmacSha1_80,
		Keys: SessionKeys{
			LocalMasterKey: bKey, LocalMasterSalt: bSalt,
			RemoteMasterKey: aKey, RemoteMasterSalt: aSalt,
		},
	}
	return a, b
}

// TestAcceptStreamCloseRace checks that a stream accepted by pion concurrently with session.Close
// is closed, instead of being tracked after Close has already drained the stream list.
// Otherwise, its reader blocks in ReadRTP forever.
func TestAcceptStreamCloseRace(t *testing.T) {
	recvConn, sendConn := net.Pipe()
	t.Cleanup(func() {
		_ = recvConn.Close()
		_ = sendConn.Close()
	})
	recvConf, sendConf := newTestConfigs(t)

	rs, err := NewSession(logger.GetLogger(), recvConn, recvConf)
	require.NoError(t, err)
	s := rs.(*session)

	sender, err := srtp.NewSessionSRTP(sendConn, sendConf)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sender.Close() })
	w, err := sender.OpenWriteStream()
	require.NoError(t, err)

	// Close the session right after pion accepts the stream, but before we start tracking it.
	var (
		accepted *srtp.ReadStreamSRTP
		closeErr error
	)
	s.afterAccept = func(r *srtp.ReadStreamSRTP) {
		accepted = r
		closeErr = s.Close()
	}

	_, err = w.WriteRTP(&prtp.Header{
		Version:        2,
		PayloadType:    8,
		SequenceNumber: 1,
		Timestamp:      160,
		SSRC:           0x11223344,
	}, make([]byte, 160))
	require.NoError(t, err)

	// Bound every blocking step, so a stall fails the test instead of hanging the suite.
	type acceptResult struct {
		r    rtp.ReadStream
		ssrc uint32
		err  error
	}
	acceptDone := make(chan acceptResult, 1)
	go func() {
		r, ssrc, err := s.AcceptStream()
		acceptDone <- acceptResult{r: r, ssrc: ssrc, err: err}
	}()
	var res acceptResult
	select {
	case res = <-acceptDone:
	case <-time.After(testTimeout):
		t.Fatal("AcceptStream did not return")
	}
	require.NoError(t, closeErr)
	require.NotNil(t, accepted)

	// The accepted stream must be closed: reads drain buffered packets and then fail.
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, err := accepted.Read(buf); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, io.EOF)
	case <-time.After(testTimeout):
		t.Fatal("stream accepted during Close was not closed, its reader is blocked")
	}

	require.ErrorIs(t, res.err, io.EOF)
	require.Nil(t, res.r)
	require.Zero(t, res.ssrc)
}

// Same as rtp.TestSessionEvictsIdleStreams: a peer that keeps changing SSRC must not grow the session without bound.
func TestSessionEvictsIdleStreams(t *testing.T) {
	keys := srtp.SessionKeys{
		LocalMasterKey:   make([]byte, 16),
		LocalMasterSalt:  make([]byte, 14),
		RemoteMasterKey:  make([]byte, 16),
		RemoteMasterSalt: make([]byte, 14),
	}
	conf := &Config{Profile: srtp.ProtectionProfileAes128CmHmacSha1_80, Keys: keys}

	cli, srv := net.Pipe()
	log := logger.GetLogger()
	sender, err := NewSession(log, cli, conf)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sender.Close() })
	sess, err := NewSession(log, srv, conf)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	w, err := sender.OpenWriteStream()
	require.NoError(t, err)

	const streams = 10 * rtp.MaxReadStreams

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		running int
		eofs    int
	)
	accepted := make(chan uint32, 1)
	go func() {
		for {
			r, ssrc, err := sess.AcceptStream()
			if err != nil {
				return
			}
			mu.Lock()
			running++
			mu.Unlock()
			wg.Go(func() {
				defer func() {
					mu.Lock()
					running--
					mu.Unlock()
				}()
				var h prtp.Header
				buf := make([]byte, rtp.MTUSize)
				for {
					if _, err := r.ReadRTP(&h, buf); err != nil {
						if err == io.EOF {
							mu.Lock()
							eofs++
							mu.Unlock()
						}
						return
					}
				}
			})
			accepted <- ssrc
		}
	}()

	payload := make([]byte, 160)
	for i := range streams {
		ssrc := uint32(0x1000 + i)
		_, err := w.WriteRTP(&prtp.Header{Version: 2, PayloadType: 8, SequenceNumber: uint16(i), SSRC: ssrc}, payload)
		require.NoError(t, err)
		select {
		case got := <-accepted:
			require.Equal(t, ssrc, got)
		case <-time.After(time.Second):
			t.Fatalf("stream %d was not accepted", i)
		}
	}

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return running <= rtp.MaxReadStreams
	}, time.Second, 5*time.Millisecond, "readers of evicted streams must return")

	mu.Lock()
	require.Equal(t, streams-rtp.MaxReadStreams, eofs)
	mu.Unlock()

	require.NoError(t, sess.Close())
	wg.Wait()
}

// Packets that fail authentication must not create streams, so a sender without the keys
// cannot evict legitimate readers by spoofing new SSRCs once the session is at MaxReadStreams.
func TestSessionUnauthenticatedSSRCsDoNotEvict(t *testing.T) {
	keys := srtp.SessionKeys{
		LocalMasterKey:   make([]byte, 16),
		LocalMasterSalt:  make([]byte, 14),
		RemoteMasterKey:  make([]byte, 16),
		RemoteMasterSalt: make([]byte, 14),
	}
	conf := &Config{Profile: srtp.ProtectionProfileAes128CmHmacSha1_80, Keys: keys}

	cli, srv := net.Pipe()
	log := logger.GetLogger()
	sender, err := NewSession(log, cli, conf)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sender.Close() })
	sess, err := NewSession(log, srv, conf)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	w, err := sender.OpenWriteStream()
	require.NoError(t, err)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		eofs int
	)
	accepted := make(chan uint32, 64)
	go func() {
		for {
			r, ssrc, err := sess.AcceptStream()
			if err != nil {
				return
			}
			wg.Go(func() {
				var h prtp.Header
				buf := make([]byte, rtp.MTUSize)
				for {
					if _, err := r.ReadRTP(&h, buf); err != nil {
						if err == io.EOF {
							mu.Lock()
							eofs++
							mu.Unlock()
						}
						return
					}
				}
			})
			accepted <- ssrc
		}
	}()

	payload := make([]byte, 160)
	for i := range rtp.MaxReadStreams {
		ssrc := uint32(0x1000 + i)
		_, err := w.WriteRTP(&prtp.Header{Version: 2, PayloadType: 8, SequenceNumber: uint16(i), SSRC: ssrc}, payload)
		require.NoError(t, err)
		select {
		case got := <-accepted:
			require.Equal(t, ssrc, got)
		case <-time.After(time.Second):
			t.Fatalf("stream %d was not accepted", i)
		}
	}

	// Forge packets for new SSRCs with a key the receiver doesn't have.
	badKey := make([]byte, 16)
	badKey[0] = 1
	forger, err := srtp.CreateContext(badKey, make([]byte, 14), srtp.ProtectionProfileAes128CmHmacSha1_80)
	require.NoError(t, err)
	for i := range 4 * rtp.MaxReadStreams {
		pkt := &prtp.Packet{
			Header:  prtp.Header{Version: 2, PayloadType: 8, SequenceNumber: uint16(i), SSRC: uint32(0x9000 + i)},
			Payload: payload,
		}
		raw, err := pkt.Marshal()
		require.NoError(t, err)
		enc, err := forger.EncryptRTP(nil, raw, nil)
		require.NoError(t, err)
		_, err = cli.Write(enc)
		require.NoError(t, err)
	}
	// net.Pipe is synchronous: once this valid packet is consumed, the forged ones were processed.
	_, err = w.WriteRTP(&prtp.Header{Version: 2, PayloadType: 8, SequenceNumber: 100, SSRC: 0x1000}, payload)
	require.NoError(t, err)

	select {
	case ssrc := <-accepted:
		t.Fatalf("unauthenticated SSRC %#x was accepted as a stream", ssrc)
	case <-time.After(50 * time.Millisecond):
	}
	mu.Lock()
	require.Zero(t, eofs, "unauthenticated packets evicted legitimate streams")
	mu.Unlock()

	require.NoError(t, sess.Close())
	wg.Wait()
}
