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

package sdp_test

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	amrwbcgo "github.com/livekit/amrwb-cgo"

	"github.com/livekit/media-sdk"
	"github.com/livekit/media-sdk/amrwb"
	. "github.com/livekit/media-sdk/sdp"
)

type amrPacketCapture struct{ packets [][]byte }

func (w *amrPacketCapture) String() string { return "AMRPacketCapture" }
func (w *amrPacketCapture) Close() error   { return nil }
func (w *amrPacketCapture) WriteRaw(p []byte) error {
	w.packets = append(w.packets, append([]byte(nil), p...))
	return nil
}

func TestAMRWBAnswerFmtpWhitespace(t *testing.T) {
	for _, c := range []struct {
		name string
		fmtp string
		exp  string
	}{
		{"compact", "octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2",
			"octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2"},
		// Some carriers put a space after each semicolon.
		{"spaces", "octet-align=0; mode-set=0,1,2; max-red=0; mode-change-capability=2",
			"octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2"},
		{"tabs", "octet-align=0;\tmode-set=0,1,2;\tmax-red=0",
			"octet-align=0;mode-set=0,1,2;max-red=0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			codecs := media.NewCodecSet()
			codecs.SetEnabled(amrwb.SDPNameOnly, true)
			data := strings.Join([]string{
				"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
				"m=audio 5004 RTP/AVP 102", "a=rtpmap:102 AMR-WB/16000",
				"a=fmtp:102 " + c.fmtp, "a=ptime:20", "a=sendrecv", "",
			}, "\r\n")
			offer, err := ParseOfferWith(codecs, []byte(data))
			require.NoError(t, err)
			answer, config, err := offer.Answer(netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
			require.NoError(t, err)
			answerData, err := answer.SDP.Marshal()
			require.NoError(t, err)
			// RFC 4867 8.3.1: the answer returns the offered mode-set
			// unmodified, declares its own max-red, and states the local
			// mode-change-capability.
			require.Contains(t, string(answerData), "a=fmtp:102 "+c.exp+"\r\n")

			_, create, ok := config.Audio.Codec.Supports(config.Audio.Info.CodecConfig)
			require.True(t, ok)
			codec := create().(media.AudioCodec)
			capture := new(amrPacketCapture)
			enc := codec.EncodeBytes(capture)
			defer enc.Close()
			require.NoError(t, enc.WriteSample(make(media.PCM16Sample, 320)))
			require.Len(t, capture.packets, 1)
			packet := capture.packets[0]
			require.GreaterOrEqual(t, len(packet), 2)
			// Bandwidth-efficient payload header: CMR(4) F(1) FT(4) Q(1).
			frameType := int((packet[0]&7)<<1 | packet[1]>>7)
			require.Equal(t, 2, frameType, "encoded frame type must be within the offered mode-set, got packet %x", packet)
		})
	}
}

func TestAMRWBAnswerOctetAligned(t *testing.T) {
	codecs := media.NewCodecSet()
	codecs.SetEnabled(amrwb.SDPNameOnly, true)
	data := strings.Join([]string{
		"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
		"m=audio 5004 RTP/AVP 102", "a=rtpmap:102 AMR-WB/16000",
		"a=fmtp:102 octet-align=1; mode-set=0,1,2", "a=ptime:20", "a=sendrecv", "",
	}, "\r\n")
	offer, err := ParseOfferWith(codecs, []byte(data))
	require.NoError(t, err)
	answer, config, err := offer.Answer(netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
	require.NoError(t, err)
	answerData, err := answer.SDP.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(answerData), "a=fmtp:102 octet-align=1;mode-set=0,1,2;max-red=0\r\n")

	_, create, ok := config.Audio.Codec.Supports(config.Audio.Info.CodecConfig)
	require.True(t, ok)
	codec := create().(media.AudioCodec)
	capture := new(amrPacketCapture)
	enc := codec.EncodeBytes(capture)
	defer enc.Close()
	require.NoError(t, enc.WriteSample(make(media.PCM16Sample, 320)))
	require.Len(t, capture.packets, 1)
	packet := capture.packets[0]
	require.GreaterOrEqual(t, len(packet), 2)
	// Octet-aligned payload header: CMR(4) R(4), then TOC: F(1) FT(4) Q(1) P(2).
	require.Equal(t, byte(0xf0), packet[0], "unexpected CMR byte, got packet %x", packet)
	frameType := int(packet[1]>>3) & 0xf
	require.Equal(t, 2, frameType, "encoded frame type must be within the offered mode-set, got packet %x", packet)
}

func TestAMRWBAnswerDeclarativeParams(t *testing.T) {
	// RFC 4867 8.3.1: max-red and the mode-change parameters describe
	// the entity that includes them. The encoder never sends redundancy,
	// so the answer declares max-red=0. The answer therefore omits mode-change-period
	// and mode-change-neighbor (this implementation demands no receive
	// restrictions) and states its own mode-change-capability: the
	// encoder uses a single fixed mode, never performs a mode change and
	// so always meets a mode-change-period of 2 (capability 2).
	codecs := media.NewCodecSet()
	codecs.SetEnabled(amrwb.SDPNameOnly, true)
	data := strings.Join([]string{
		"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
		"m=audio 5004 RTP/AVP 102", "a=rtpmap:102 AMR-WB/16000",
		"a=fmtp:102 octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2;mode-change-period=2;mode-change-neighbor",
		"a=ptime:20", "a=sendrecv", "",
	}, "\r\n")
	offer, err := ParseOfferWith(codecs, []byte(data))
	require.NoError(t, err)
	answer, _, err := offer.Answer(netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
	require.NoError(t, err)
	answerData, err := answer.SDP.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(answerData), "a=fmtp:102 octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2\r\n")
	require.NotContains(t, string(answerData), "mode-change-period")
	require.NotContains(t, string(answerData), "mode-change-neighbor")
}

func TestAMRWBAnswerOmitsUnofferedParams(t *testing.T) {
	// Answered fmtp must only contain parameters echoed or negotiated from
	// the offer, plus this side's own declarative max-red (RFC 4867 8.3.1:
	// unknown offer parameters are dropped from the answer, not invented).
	codecs := media.NewCodecSet()
	codecs.SetEnabled(amrwb.SDPNameOnly, true)
	data := strings.Join([]string{
		"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
		"m=audio 5004 RTP/AVP 102", "a=rtpmap:102 AMR-WB/16000",
		"a=fmtp:102 unknown-param=1;octet-align=0",
		"a=ptime:20", "a=sendrecv", "",
	}, "\r\n")
	offer, err := ParseOfferWith(codecs, []byte(data))
	require.NoError(t, err)
	answer, _, err := offer.Answer(netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
	require.NoError(t, err)
	answerData, err := answer.SDP.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(answerData), "a=fmtp:102 octet-align=0;mode-set=8;max-red=0\r\n")
	require.NotContains(t, string(answerData), "unknown-param")
	require.NotContains(t, string(answerData), "mode-change")
}

func TestAMRWBRejectUnimplementedParams(t *testing.T) {
	for _, c := range []struct {
		name    string
		fmtp    string
		accepts bool
		answer  string
	}{
		// Not implemented: offers enabling these must be rejected entirely
		// instead of answered with a mismatched configuration. fmtp
		// parameter names are case-insensitive (RFC 4867 8.3.3), so the
		// checks must catch every spelling.
		{"crc", "octet-align=0;crc=1", false, ""},
		{"crc-upper-case", "octet-align=1;CRC=1", false, ""},
		{"robust-sorting", "octet-align=0;robust-sorting=1", false, ""},
		{"robust-sorting-mixed-case", "octet-align=1;Robust-Sorting=1", false, ""},
		// Interleaving is selected by presence, not by value (RFC 4867
		// 8.2): the value is a group size and there is no "off" spelling,
		// so any offered interleaving must be rejected, with or without
		// octet alignment.
		{"interleaving", "octet-align=0;interleaving=3", false, ""},
		{"interleaving-octet-aligned", "octet-align=1;interleaving=3", false, ""},
		{"interleaving-zero", "octet-align=0;interleaving=0", false, ""},
		{"interleaving-zero-octet-aligned", "octet-align=1;interleaving=0", false, ""},
		{"interleaving-valueless", "octet-align=1;interleaving", false, ""},
		{"interleaving-mixed-case", "octet-align=1;INTERLEAVING=0", false, ""},
		// AMR-WB speech modes are 0-8: the encoder cannot send any other.
		{"mode-set-out-of-range", "octet-align=0;mode-set=0,1,9", false, ""},
		{"mode-set-negative", "octet-align=0;mode-set=-1,2", false, ""},
		// Disabled crc/robust-sorting values restate the defaults and must
		// be accepted, and RFC 4867 8.3.1 requires the answer to return
		// offered transport parameters unmodified, including an explicit
		// 0. Mixed-case names are answered with the canonical spelling.
		{"crc-off", "octet-align=0;crc=0", true, "a=fmtp:102 octet-align=0;crc=0;mode-set=8;max-red=0\r\n"},
		{"robust-sorting-off", "octet-align=0;robust-sorting=0", true, "a=fmtp:102 octet-align=0;robust-sorting=0;mode-set=8;max-red=0\r\n"},
		{"mixed-case-off", "OCTET-ALIGN=1;CRC=0;Robust-Sorting=0", true, "a=fmtp:102 octet-align=1;crc=0;robust-sorting=0;mode-set=8;max-red=0\r\n"},
		// The mode-change parameters are declarative and describe the
		// entity that includes them (RFC 4867 8.3.1): the answer states
		// this encoder's own capability (2 — a fixed mode never changes)
		// instead of echoing the offerer's, whenever the offer brings up
		// mode-change negotiation, including the period-without-capability
		// combination the RFC explicitly allows.
		{"capability-off", "octet-align=0;mode-change-capability=1", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0;mode-change-capability=2\r\n"},
		{"period-without-capability", "octet-align=0;mode-change-period=2", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0;mode-change-capability=2\r\n"},
		{"mixed-case-declarative", "octet-align=0;MODE-SET=0,1,2;Max-Red=0;MODE-CHANGE-CAPABILITY=1", true, "a=fmtp:102 octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2\r\n"},
		{"neighbor", "octet-align=0;mode-change-neighbor=1", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0\r\n"},
		{"neighbor-valueless", "octet-align=0;mode-change-neighbor", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0\r\n"},
		// max-red is declarative: the answer states this side's 0,
		// whatever the offer said.
		{"max-red-nonzero", "octet-align=0;max-red=100", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0\r\n"},
		{"max-red-malformed", "octet-align=0;max-red=abc", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0\r\n"},
		{"none", "", true, "a=fmtp:102 octet-align=0;mode-set=8;max-red=0\r\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			codecs := media.NewCodecSet()
			codecs.SetEnabled(amrwb.SDPNameOnly, true)
			lines := []string{
				"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
				"m=audio 5004 RTP/AVP 102", "a=rtpmap:102 AMR-WB/16000",
			}
			if c.fmtp != "" {
				lines = append(lines, "a=fmtp:102 "+c.fmtp)
			}
			lines = append(lines, "a=ptime:20", "a=sendrecv", "")
			offer, err := ParseOfferWith(codecs, []byte(strings.Join(lines, "\r\n")))
			require.NoError(t, err)
			answer, _, err := offer.Answer(netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
			if !c.accepts {
				require.Equal(t, ErrNoCommonMedia, err)
				return
			}
			require.NoError(t, err)
			answerData, err := answer.SDP.Marshal()
			require.NoError(t, err)
			require.Contains(t, string(answerData), "a=rtpmap:102 AMR-WB/16000\r\n")
			require.Contains(t, string(answerData), c.answer)
		})
	}
}

// encodeAMRFrame encodes one 20ms frame with the negotiated codec and parses the payload back.
func encodeAMRFrame(t *testing.T, audio *AudioConfig, format amrwbcgo.Format) amrwbcgo.Packet {
	t.Helper()
	_, create, ok := audio.Codec.Supports(audio.Info.CodecConfig)
	require.True(t, ok)
	capture := new(amrPacketCapture)
	enc := create().(media.AudioCodec).EncodeBytes(capture)
	defer enc.Close()
	require.NoError(t, enc.WriteSample(make(media.PCM16Sample, 320)))
	require.Len(t, capture.packets, 1)
	var p amrwbcgo.Packet
	require.NoError(t, p.Unmarshal(format, capture.packets[0]))
	require.Len(t, p.Frames, 1)
	return p
}

// As the offerer, the answer's mode-set binds the encoder (RFC 4867 8.3.1). We've seen a peer
// that only took low modes; an answer without a mode-set (pjsua omits it) leaves all modes open.
func TestAMRWBOffererAppliesAnswerModeSet(t *testing.T) {
	for _, c := range []struct {
		name string
		fmtp string
		mode amrwbcgo.FrameType
	}{
		{"restricted", "a=fmtp:101 octet-align=0;mode-set=0,1,2", 2},
		{"no mode-set", "a=fmtp:101 octet-align=0", 8},
		{"no fmtp", "", 8},
	} {
		t.Run(c.name, func(t *testing.T) {
			codecs := media.NewCodecSet()
			codecs.SetEnabled(amrwb.SDPNameOnly, true)
			offer, err := NewOfferWith(codecs, netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
			require.NoError(t, err)
			offerData, err := offer.SDP.Marshal()
			require.NoError(t, err)
			require.Contains(t, string(offerData), "a=fmtp:101 octet-align=0;mode-set=8;max-red=0\r\n")
			require.Contains(t, string(offerData), "a=maxptime:20\r\n")

			lines := []string{
				"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
				"m=audio 5004 RTP/AVP 101", "a=rtpmap:101 AMR-WB/16000",
			}
			if c.fmtp != "" {
				lines = append(lines, c.fmtp)
			}
			lines = append(lines, "a=ptime:20", "a=sendrecv", "")
			answer, err := ParseAnswerWith(codecs, []byte(strings.Join(lines, "\r\n")))
			require.NoError(t, err)
			config, err := answer.Apply(offer, EncryptionNone)
			require.NoError(t, err)
			p := encodeAMRFrame(t, &config.Audio, amrwbcgo.RTPBandwidthEfficient)
			require.Equal(t, c.mode, p.Frames[0].Type)
		})
	}
}

// Some carriers offer AMR-WB twice: bandwidth-efficient first, then octet-aligned. Take the first.
func TestAMRWBAnswerTelnyxBothFormats(t *testing.T) {
	codecs := media.NewCodecSet()
	codecs.SetEnabled(amrwb.SDPNameOnly, true)
	data := strings.Join([]string{
		"v=0", "o=- 1 1 IN IP4 192.0.2.1", "s=-", "c=IN IP4 192.0.2.1", "t=0 0",
		"m=audio 5004 RTP/AVP 103 104 0 101", "a=rtpmap:103 AMR-WB/16000",
		"a=fmtp:103 octet-align=0; mode-set=0,1,2; max-red=0; mode-change-capability=2",
		"a=rtpmap:104 AMR-WB/16000",
		"a=fmtp:104 octet-align=1; mode-set=0,1,2; max-red=0; mode-change-capability=2",
		"a=rtpmap:0 PCMU/8000", "a=rtpmap:101 telephone-event/16000", "a=fmtp:101 0-16",
		"a=ptime:20", "a=sendrecv", "",
	}, "\r\n")
	offer, err := ParseOfferWith(codecs, []byte(data))
	require.NoError(t, err)
	answer, config, err := offer.Answer(netip.MustParseAddr("192.0.2.2"), 5006, EncryptionNone)
	require.NoError(t, err)
	answerData, err := answer.SDP.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(answerData), "a=rtpmap:103 AMR-WB/16000\r\n")
	require.NotContains(t, string(answerData), "104")
	require.Contains(t, string(answerData), "a=fmtp:103 octet-align=0;mode-set=0,1,2;max-red=0;mode-change-capability=2\r\n")
	p := encodeAMRFrame(t, &config.Audio, amrwbcgo.RTPBandwidthEfficient)
	require.Equal(t, amrwbcgo.FrameType(2), p.Frames[0].Type)
	require.Equal(t, amrwbcgo.CMRNoRequest, p.CMR)
}
