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

package srtp

import (
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"

	prtp "github.com/pion/rtp"
	"github.com/pion/srtp/v3"

	"github.com/livekit/protocol/logger"

	"github.com/livekit/media-sdk/rtp"
)

var defaultProfiles = []ProtectionProfile{
	"AES_CM_128_HMAC_SHA1_80",
	"AES_CM_128_HMAC_SHA1_32",
	"AES_256_CM_HMAC_SHA1_80",
	"AES_256_CM_HMAC_SHA1_32",
}

func DefaultProfiles() ([]Profile, error) {
	out := make([]Profile, 0, len(defaultProfiles))
	for i, p := range defaultProfiles {
		sp, err := p.Parse()
		if err != nil {
			return nil, err
		}
		keyLen, err := sp.KeyLen()
		if err != nil {
			return nil, err
		}
		saltLen, err := sp.SaltLen()
		if err != nil {
			return nil, err
		}
		key := make([]byte, keyLen)
		salt := make([]byte, saltLen)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		out = append(out, Profile{
			Index:   i + 1,
			Profile: p,
			Key:     key,
			Salt:    salt,
		})
	}
	return out, nil
}

// Options carries the local SRTP material to use for an offer or an answer.
type Options struct {
	// Profiles to advertise as our own. Generated with DefaultProfiles if empty.
	// Passing the same set again keeps our master keys stable across re-offers.
	Profiles []Profile
}

// LocalProfiles returns the profiles from o, generating a fresh set if o is nil or empty.
func (o *Options) LocalProfiles() ([]Profile, error) {
	if o != nil && len(o.Profiles) != 0 {
		return o.Profiles, nil
	}
	return DefaultProfiles()
}

type ProtectionProfile string

func (p ProtectionProfile) Parse() (srtp.ProtectionProfile, error) {
	switch p {
	case "AES_CM_128_HMAC_SHA1_80":
		return srtp.ProtectionProfileAes128CmHmacSha1_80, nil
	case "AES_CM_128_HMAC_SHA1_32":
		return srtp.ProtectionProfileAes128CmHmacSha1_32, nil
	case "AES_256_CM_HMAC_SHA1_80":
		return srtp.ProtectionProfileAes256CmHmacSha1_80, nil
	case "AES_256_CM_HMAC_SHA1_32":
		return srtp.ProtectionProfileAes256CmHmacSha1_32, nil
	default:
		return 0, fmt.Errorf("unsupported profile %q", p)
	}
}

type Profile struct {
	Index    int
	Profile  ProtectionProfile
	Key      []byte
	Salt     []byte
	MKI      []byte // Master Key Identifier, nil if not present
	Lifetime uint64 // TODO: This is just a placeholder for future use
}

type Config = srtp.Config
type ContextOption = srtp.ContextOption
type SessionKeys = srtp.SessionKeys

// Expects a byte slice containing MKI value encoded in big-endian.
// Will be appended to packets we send.
func MasterKeyIndicator(mki []byte) ContextOption {
	return srtp.MasterKeyIndicator(mki)
}

func NewSession(log logger.Logger, conn net.Conn, conf *Config) (rtp.Session, error) {
	s, err := srtp.NewSessionSRTP(conn, conf)
	if err != nil {
		return nil, err
	}
	return &session{log: log, s: s}, nil
}

type session struct {
	log logger.Logger
	s   *srtp.SessionSRTP

	mu      sync.Mutex
	closed  bool
	streams []*readStream
	packets atomic.Uint64 // packets read so far; orders streams by their last activity

	// afterAccept is a test hook, called after pion accepts a stream, but before it's tracked.
	afterAccept func(r *srtp.ReadStreamSRTP)
}

func (s *session) OpenWriteStream() (rtp.WriteStream, error) {
	w, err := s.s.OpenWriteStream()
	if err != nil {
		return nil, err
	}
	return writeStream{w: w}, nil
}

func (s *session) AcceptStream() (rtp.ReadStream, uint32, error) {
	r, ssrc, err := s.s.AcceptStream()
	if err != nil {
		return nil, 0, err
	}
	if s.afterAccept != nil {
		s.afterAccept(r)
	}
	rs := &readStream{s: s, r: r}
	rs.lastPacket.Store(s.packets.Load())
	s.mu.Lock()
	if s.closed {
		// Close already drained the stream list, so it won't close this stream.
		s.mu.Unlock()
		_ = r.Close()
		return nil, 0, io.EOF
	}
	// pion/srtp does not close individual streams, keep track of them
	var evicted *readStream
	if len(s.streams) >= rtp.MaxReadStreams {
		// Same limit as rtp.Session: close the least recently active stream to make room for the new one.
		evicted = s.removeIdleStreamLocked()
	}
	s.streams = append(s.streams, rs)
	s.mu.Unlock()
	if evicted != nil {
		_ = evicted.r.Close() // its ReadRTP returns io.EOF
	}
	return rs, ssrc, nil
}

// removeIdleStreamLocked removes the least recently active stream from the session and returns it.
// The caller must close it after releasing s.mu.
// Must be called with s.mu held.
func (s *session) removeIdleStreamLocked() *readStream {
	if len(s.streams) == 0 {
		return nil
	}
	i := 0
	for j, o := range s.streams {
		if o.lastPacket.Load() < s.streams[i].lastPacket.Load() {
			i = j
		}
	}
	r := s.streams[i]
	s.streams = slices.Delete(s.streams, i, i+1)
	return r
}

func (s *session) Close() error {
	err := s.s.Close() // Stop packets first

	s.mu.Lock()
	s.closed = true
	streams := s.streams
	s.streams = nil
	s.mu.Unlock()
	for _, r := range streams {
		_ = r.r.Close()
	}
	return err
}

type writeStream struct {
	w *srtp.WriteStreamSRTP
}

func (w writeStream) String() string {
	return "SRTPWriteStream"
}

func (w writeStream) WriteRTP(h *prtp.Header, payload []byte) (int, error) {
	return w.w.WriteRTP(h, payload)
}

type readStream struct {
	s          *session
	r          *srtp.ReadStreamSRTP
	lastPacket atomic.Uint64 // value of session.packets when this stream last got a packet
}

func (r *readStream) ReadRTP(h *prtp.Header, payload []byte) (int, error) {
	buf := payload
	n, err := r.r.Read(buf)
	if err != nil {
		return 0, err
	}
	r.lastPacket.Store(r.s.packets.Add(1))
	var p rtp.Packet
	if err = p.Unmarshal(buf[:n]); err != nil {
		return 0, err
	}
	*h = p.Header
	n = copy(payload, p.Payload)
	return n, nil
}
