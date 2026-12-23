package transcode_test

import (
	"testing"

	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/ffmpeg"
	"github.com/bcc-code/bcc-media-flows/services/transcode"
	"github.com/bcc-code/bcc-media-flows/utils"
	"github.com/bcc-code/bcc-media-flows/utils/testutils"
	"github.com/stretchr/testify/assert"
)

func Test_H264Video_WeirdResolutions(t *testing.T) {
	testFile := paths.MustParse("./testdata/generated/h264_weird_resolutions.mov")

	testutils.GenerateVideoFile(testFile, testutils.VideoGeneratorParams{
		DAR:       "16/9",
		SAR:       "608/405",
		Width:     720,
		Height:    608,
		Duration:  5,
		FrameRate: 25,
		Profile:   "3",
	})

	r, err := transcode.VideoH264(common.VideoInput{
		Bitrate: "320k",
		Resolution: utils.Resolution{
			Width:  320,
			Height: 180,
		},
		FrameRate:       25,
		DestinationPath: testFile.Dir(),
		Path:            testFile,
	}, func(i ffmpeg.Progress) {})

	assert.NoError(t, err)
	assert.NotNil(t, r)

	// 720x608 does not fill 320x180.
	info, err := ffmpeg.GetStreamInfo(r.OutputPath.Local())
	assert.NoError(t, err)
	assert.Equal(t, 180, info.Height)
	assert.Less(t, info.Width, 320)
	assert.Equal(t, info.Width, r.Resolution.Width)
	assert.Equal(t, info.Height, r.Resolution.Height)
}
