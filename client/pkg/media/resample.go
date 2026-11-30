package media

import (
	"io"

	"openquasar/pkg/audiowav"
)

// Resampler linearly interpolates S16_LE PCM frames (mono or stereo).
// Delegated to pkg/audiowav so media and yandexmusic share one tested implementation.
type Resampler = audiowav.Resampler

func NewResampler(src io.Reader, srcRate, dstRate int) io.Reader {
	return audiowav.NewResampler(src, srcRate, dstRate)
}

func NewChannelResampler(src io.Reader, srcRate, dstRate, channels int) io.Reader {
	return audiowav.NewChannelResampler(src, srcRate, dstRate, channels)
}
