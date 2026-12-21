package amrwb

import (
	"bufio"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"testing"

	"github.com/livekit/amrwb-cgo"
	"github.com/livekit/media-sdk"
	"github.com/livekit/media-sdk/res"
	"github.com/livekit/media-sdk/res/testdata"
	"github.com/livekit/media-sdk/rtp"
)

const rate = 16000

func TestAMRWB(t *testing.T) {
	frames := readOGG()

	modes := [9]amrwb.Mode{
		amrwb.Mode6Kb,
		amrwb.Mode8Kb,
		amrwb.Mode12Kb,
		amrwb.Mode14Kb,
		amrwb.Mode16Kb,
		amrwb.Mode18Kb,
		amrwb.Mode20Kb,
		amrwb.Mode23Kb,
		amrwb.Mode24Kb,
	}

	const selFrame = 41

	pcmHash := [9][]string{
		0: {"fe38718f5e8217999902cf6c54e1f519aa3c6200"},
		1: {"7c7e99ee9f82e57b08d2c02e713336126b20f3a3"},
		2: {"64840056d2eefb08b466afedbe87e14066e7f6a3"},
		3: {"c0a92f60c955185cd1e07d680fae8ad857d77955"},
		4: {"3f387aae08d5ec736c9e838f38ff73d16baf55ba"},
		5: {"5ec10857b0316aa6d74d353934c39b7e0b301043"},
		6: {"aaaf0973448ad42ff300fc20d18a7ec8ab8ec3c2"},
		7: {"f9dcd05131aa118a64ae458a543a13a5306bb765"},
		8: {"28187772484defcf8bda41e347d8ee1a11f390ff"},
	}

	t.Run("storage", func(t *testing.T) {
		const format = Storage
		hashes := [9][]string{
			0: {"a5199c9bf5fbef1fc56ffbf6c4e13a5a00ae15fb"},
			1: {
				"dabd16afd6fcacefc26d221e3fa06a2bc6644076", // mac
				"cdb173454b66f61bf3e783285d10d598f5686824", // linux
			},
			2: {
				"61d20f4e120dd13e2fbaaf74dd3c08863ed5a557", // mac
				"029223c3b4a263c7e472020954b9560b23d3b46f", // linux
			},
			3: {
				"bece54885e71b89dfcd86c8cbe7ce9fd2fefb4f7", // mac
				"4e43af5ec9e6de64828276d31b85d3f153b2e17a", // linux
			},
			4: {
				"67fa8975e5757d3b83aba349a7cc1f4e5d06ff66", // mac
				"a6cba7433d37e36718c8d4a31109e53a87ab699b", // linux
			},
			5: {
				"6f9c014385c8e7dbde780ae2e4a89b03b5e03dcb", // mac
				"484fb0173d291785a914876e9dab6c302117e635", // linux
			},
			6: {
				"039be8ddd5d2de4bb148d166552e6d59eebb3e40", // mac
				"39d075885e5cdfcff597e0ee64d599793446c9ab", // linux
			},
			7: {
				"2d0346353617d23bb59a6519167707115be2245e", // mac
				"f410a08e3ca0644663efbd92e047da64554abd3e", // linux
			},
			8: {
				"266c17405ad9cb6057bfe1a3e0cf764c448a10a0", // mac
				"b3d9349b01e93c523311e587d639142d0c79546b", // linux
			},
		}
		for mi, mode := range modes {
			t.Run(fmt.Sprintf("mode %d", mi), func(t *testing.T) {
				hashes := hashes[mi]

				blocks := encodeAMR(t, format, mode, frames)
				t.Logf("block: %x", blocks[selFrame])

				name := fmt.Sprintf("testdata_mode_%d", mode)

				hashAMR := dumpAMR(t, name+".amrwb", blocks)
				ffmpegAMRFileToOGG(t, name+".amrwb")
				if !slices.Contains(hashes, hashAMR) {
					t.Errorf("unexpected amrwb hash %s", hashAMR)
				}

				out := decodeAMR(t, format, blocks)

				hashOut := dumpPCM(t, name+".s16le", out)
				ffmpegPCMFileToOGG(t, name+".s16le")
				if !slices.Contains(pcmHash[mi], hashOut) {
					t.Errorf("unexpected output hash %s", hashOut)
				}
			})
		}
	})
	t.Run("rtp", func(t *testing.T) {
		const format = RTPBandwidthEfficient
		hashes := [9][]string{
			0: {"97806c07f67c6dc9559c7493f84b20ddd142eae2"},
			1: {
				"270a13237d862e9e20e725a0a9484edddc3b4f00", // mac
				"a4819af7e4a41ffd916671e632db55e85151995b", // linux
			},
			2: {
				"607966a93720aaa1c8425e08b6471f58282c0884", // mac
				"837c6def6dbd34aeb466bfc255c084cbc5af4ca9", // linux
			},
			3: {
				"8a620e9c3ce1656ea07804be210befe5c878f3f3", // mac
				"a64abd663ade6a5ebb2c9f6e539a669b935ca23f", // linux
			},
			4: {
				"9121d8781a397f4784174f15309f6f48d86db338", // mac
				"8b2ffe416d0a0f7e7d06baf44369f9ed4bb51388", // linux
			},
			5: {
				"a6e005daf0e8040530157be090934376610beeb7", // mac
				"d4aba015c82e362fe1582cba7ee94579abed9aa9", // linux
			},
			6: {
				"4497873be7c5574468e68c0718a5e57d3c8ac099", // mac
				"e4cc30e3a4e6e0f65a08d7764ba208ab432ab9aa", // linux
			},
			7: {
				"b73f2049b96be4793f611339e4d3435ec19a8760", // mac
				"31e80f7eb50f12a552e86b547eda421defa7bd16", // linux
			},
			8: {
				"7aa1a489f7f951ab421f0e462abb18c7d4c00c68", // mac
				"cbe884fc78d580078ccdb3ed7acec77928cffa52", // linux
			},
		}
		for mi, mode := range modes {
			t.Run(fmt.Sprintf("mode %d", mi), func(t *testing.T) {
				hashes := hashes[mi]

				blocks := encodeAMR(t, format, mode, frames)
				t.Logf("block: %x", blocks[selFrame])

				name := fmt.Sprintf("testdata_rtp_mode_%d", mode)

				hashAMR := dumpAMR(t, name+".amrwb", blocks)
				if !slices.Contains(hashes, hashAMR) {
					t.Errorf("unexpected amrwb hash %s", hashAMR)
				}

				out := decodeAMR(t, format, blocks)

				hashOut := dumpPCM(t, name+".s16le", out)
				ffmpegPCMFileToOGG(t, name+".s16le")
				if !slices.Contains(pcmHash[mi], hashOut) {
					t.Errorf("unexpected output hash %s", hashOut)
				}
			})
		}
	})
	t.Run("rtp octet", func(t *testing.T) {
		const format = RTPOctetAligned
		for mi, mode := range modes {
			t.Run(fmt.Sprintf("mode %d", mi), func(t *testing.T) {
				// Octet-aligned TOC matches the storage frame header (F=0),
				// so each block must be the storage block prefixed by the CMR byte.
				ref := encodeAMR(t, Storage, mode, frames)

				blocks := encodeAMR(t, format, mode, frames)
				t.Logf("block: %x", blocks[selFrame])
				if len(blocks) != len(ref) {
					t.Fatalf("unexpected block count: %d vs %d", len(blocks), len(ref))
				}
				for i, b := range blocks {
					if len(b) == 0 || b[0] != 0xf0 || !slices.Equal([]byte(b[1:]), []byte(ref[i])) {
						t.Fatalf("unexpected block %d: %x (storage: %x)", i, b, ref[i])
					}
				}

				name := fmt.Sprintf("testdata_rtp_octet_mode_%d", mode)

				out := decodeAMR(t, format, blocks)

				hashOut := dumpPCM(t, name+".s16le", out)
				ffmpegPCMFileToOGG(t, name+".s16le")
				if !slices.Contains(pcmHash[mi], hashOut) {
					t.Errorf("unexpected output hash %s", hashOut)
				}
			})
		}
	})
}

func readOGG() []media.PCM16Sample {
	return res.ReadOggAudioFile(testdata.TestAudioOgg16K, rate, 1)
}

func encodeAMR(t testing.TB, format amrwb.Format, mode amrwb.Mode, frames []media.PCM16Sample) []Sample {
	blocks := make([]Sample, 0, len(frames))
	fw := media.NewFrameWriter(&blocks, rate)

	enc := EncodeWith(fw, format, mode)
	t.Cleanup(func() {
		enc.Close()
	})
	for i, frame := range frames {
		err := enc.WriteSample(frame)
		if err != nil {
			t.Errorf("encoding frame %d/%d: %v", i+1, len(frames), err)
		}
	}
	return blocks
}

func removeAfterTest(t testing.TB, name string) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		_ = os.Remove(name)
	})
}

func dumpAMR(t testing.TB, name string, blocks []Sample) string {
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	removeAfterTest(t, name)

	h := sha1.New()
	bw := bufio.NewWriter(io.MultiWriter(f, h))
	bw.WriteString(amrwb.Magic)
	for _, block := range blocks {
		bw.Write(block)
	}
	bw.Flush()

	return hex.EncodeToString(h.Sum(nil))
}

func decodeAMR(t testing.TB, format amrwb.Format, blocks []Sample) []media.PCM16Sample {
	var out []media.PCM16Sample
	pw := media.NewPCM16FrameWriter(&out, rate)

	dec := Decode(pw, format)
	t.Cleanup(func() {
		dec.Close()
	})
	for _, block := range blocks {
		err := dec.WriteSample(block)
		if err != nil {
			t.Error(err)
		}
	}
	return out
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

func dumpPCM(t testing.TB, name string, data []media.PCM16Sample) string {
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	removeAfterTest(t, name)

	h := sha1.New()
	bw := bufio.NewWriter(io.MultiWriter(f, h))
	err = media.DumpFramesPCM16(struct {
		io.Writer
		io.Closer
	}{
		Writer: bw,
		Closer: nopCloser{},
	}, rate, data)
	if err != nil {
		t.Fatal(err)
	}
	bw.Flush()

	return hex.EncodeToString(h.Sum(nil))
}

func ffmpegAMRFileToOGG(t testing.TB, name string) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Log("ffmpeg not found in $PATH")
		return
	}
	out := name + ".ogg"
	removeAfterTest(t, out)
	err := exec.Command("ffmpeg",
		"-nostdin", "-y",
		"-i", name, out,
	).Run()
	if err != nil {
		t.Error(err)
	}
}

func ffmpegPCMFileToOGG(t testing.TB, name string) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Log("ffmpeg not found in $PATH")
		return
	}
	out := name + ".ogg"
	removeAfterTest(t, out)
	err := exec.Command("ffmpeg",
		"-nostdin", "-y",
		"-f", "s16le", "-ar", "16000", "-ac", "1",
		"-i", name, out,
	).Run()
	if err != nil {
		t.Error(err)
	}
}

// More than one frame per write goes out as one single-frame payload per frame:
// concatenated single-frame RTP payloads are not a valid multi-frame payload.
func TestEncodeOnePayloadPerFrame(t *testing.T) {
	for _, format := range []Format{RTPBandwidthEfficient, RTPOctetAligned} {
		var blocks []Sample
		enc := EncodeWith(media.NewFrameWriter(&blocks, rate), format, amrwb.Mode12Kb)
		defer enc.Close()
		if err := enc.WriteSample(make(media.PCM16Sample, 3*amrwb.PCMFrameSize)); err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 3 {
			t.Fatalf("format %d: got %d payloads, want 3", format, len(blocks))
		}
		for i, b := range blocks {
			var p amrwb.Packet
			if err := p.Unmarshal(format, b); err != nil {
				t.Fatalf("format %d: payload %d: %v", format, i, err)
			}
			if len(p.Frames) != 1 {
				t.Errorf("format %d: payload %d has %d frames", format, i, len(p.Frames))
			}
			// We never request a mode, peers may switch to any CMR they receive.
			if p.CMR != amrwb.CMRNoRequest {
				t.Errorf("format %d: payload %d has CMR %d", format, i, p.CMR)
			}
		}
	}
}

// A payload with several frames, as pjmedia sends for ptime > 20, decodes to all of them.
func TestDecodeMultiFramePayload(t *testing.T) {
	for _, format := range []Format{RTPBandwidthEfficient, RTPOctetAligned} {
		var blocks []Sample
		enc := EncodeWith(media.NewFrameWriter(&blocks, rate), format, amrwb.Mode12Kb)
		defer enc.Close()
		if err := enc.WriteSample(make(media.PCM16Sample, 3*amrwb.PCMFrameSize)); err != nil {
			t.Fatal(err)
		}
		p := amrwb.Packet{CMR: amrwb.CMRNoRequest}
		for _, b := range blocks {
			var one amrwb.Packet
			if err := one.Unmarshal(format, b); err != nil {
				t.Fatal(err)
			}
			p.Frames = append(p.Frames, one.Frames...)
		}
		payload, err := p.Append(nil, format)
		if err != nil {
			t.Fatal(err)
		}
		// An empty payload, such as a padding-only RTP packet, decodes to nothing.
		out := decodeAMR(t, format, []Sample{nil, payload})
		var n int
		for _, s := range out {
			n += len(s)
		}
		if n != 3*amrwb.PCMFrameSize {
			t.Errorf("format %d: decoded %d samples, want %d", format, n, 3*amrwb.PCMFrameSize)
		}
	}
}

func TestWriteAfterClose(t *testing.T) {
	var blocks []Sample
	enc := EncodeWith(media.NewFrameWriter(&blocks, rate), RTPBandwidthEfficient, amrwb.Mode12Kb)
	if err := enc.WriteSample(make(media.PCM16Sample, amrwb.PCMFrameSize)); err != nil {
		t.Fatal(err)
	}
	enc.Close()
	if err := enc.WriteSample(make(media.PCM16Sample, amrwb.PCMFrameSize)); err == nil {
		t.Error("encoder: no error after Close")
	}

	var out []media.PCM16Sample
	dec := Decode(media.NewPCM16FrameWriter(&out, rate), RTPBandwidthEfficient)
	if err := dec.WriteSample(blocks[0]); err != nil {
		t.Fatal(err)
	}
	dec.Close()
	if err := dec.WriteSample(blocks[0]); err == nil {
		t.Error("decoder: no error after Close")
	}
}

// With RTP timestamps, frames at or before the last decoded one are skipped: redundant copies,
// duplicates and late packets. A big step back is a timestamp reset and decodes normally.
func TestDecodeSkipsRepeatedFrames(t *testing.T) {
	const format = RTPBandwidthEfficient
	var blocks []Sample
	enc := EncodeWith(media.NewFrameWriter(&blocks, rate), format, amrwb.Mode12Kb)
	defer enc.Close()
	if err := enc.WriteSample(make(media.PCM16Sample, 3*amrwb.PCMFrameSize)); err != nil {
		t.Fatal(err)
	}
	var frames []amrwb.Frame
	for _, b := range blocks {
		var p amrwb.Packet
		if err := p.Unmarshal(format, b); err != nil {
			t.Fatal(err)
		}
		frames = append(frames, p.Frames...)
	}
	// payload of n frames, built from the encoded ones.
	payload := func(n int) []byte {
		if n == 0 {
			return nil // padding-only RTP packet
		}
		p := amrwb.Packet{CMR: amrwb.CMRNoRequest, Frames: frames[:n]}
		b, err := p.Append(nil, format)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const frame = amrwb.PCMFrameSize
	type packet struct {
		ts     uint32
		frames int
		want   int // frames decoded
	}
	for _, c := range []struct {
		name    string
		packets []packet
	}{
		{"steady", []packet{{0, 1, 1}, {frame, 1, 1}, {2 * frame, 1, 1}}},
		// max-red: each packet repeats the previous frame ahead of the new one.
		{"redundancy", []packet{{0, 1, 1}, {0, 2, 1}, {frame, 2, 1}, {2 * frame, 2, 1}}},
		{"duplicate", []packet{{0, 1, 1}, {frame, 1, 1}, {frame, 1, 0}}},
		{"late", []packet{{0, 1, 1}, {2 * frame, 1, 1}, {frame, 1, 0}, {3 * frame, 1, 1}}},
		{"gap", []packet{{0, 1, 1}, {10 * frame, 1, 1}}},
		{"empty", []packet{{0, 1, 1}, {frame, 0, 0}, {frame, 1, 1}}},
		{"reset back", []packet{{100 * SampleRate, 1, 1}, {0, 1, 1}, {frame, 1, 1}}},
		{"wraparound", []packet{{1<<32 - frame, 1, 1}, {0, 2, 2}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out []media.PCM16Sample
			h := rtp.HandlePayload(media.DecodeBytes[Sample](Decode(media.NewPCM16FrameWriter(&out, rate), format)), 101)
			defer h.Close()
			for i, p := range c.packets {
				before := len(out)
				if err := h.HandleRTP(&rtp.Header{Timestamp: p.ts}, payload(p.frames)); err != nil {
					t.Fatalf("packet %d: %v", i, err)
				}
				var got int
				for _, s := range out[before:] {
					got += len(s)
				}
				if got != p.want*frame {
					t.Errorf("packet %d: decoded %d samples, want %d", i, got, p.want*frame)
				}
			}
		})
	}
}
