//go:build !cgo

package media

// soxr and speex need cgo, so they fall back to beep.

func resampleBufferSoxr(dst PCM16Sample, dstSampleRate int, src PCM16Sample, srcSampleRate int, opts *resampleOptions) PCM16Sample {
	return resampleBufferBeep(dst, dstSampleRate, src, srcSampleRate, opts)
}

func newResampleWriterSoxr(w WriteCloser[PCM16Sample], sampleRate int, opts *resampleOptions) WriteCloser[PCM16Sample] {
	return newResampleWriterBeep(w, sampleRate, opts)
}

func resampleBufferSpeex(dst PCM16Sample, dstSampleRate int, src PCM16Sample, srcSampleRate int, opts *resampleOptions) PCM16Sample {
	return resampleBufferBeep(dst, dstSampleRate, src, srcSampleRate, opts)
}

func newResampleWriterSpeex(w WriteCloser[PCM16Sample], sampleRate int, opts *resampleOptions) WriteCloser[PCM16Sample] {
	return newResampleWriterBeep(w, sampleRate, opts)
}
