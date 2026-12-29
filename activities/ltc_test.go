package activities

import (
	"fmt"
	"testing"

	"github.com/bcc-code/bcc-media-flows/environment"
	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/utils/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
)

const (
	ltcTestTimecode = "13:50:38:05"
	ltcTestStart    = ((13*60+50)*60+38)*48000 + 5*1920
)

func measureLTCOffset(t *testing.T, video, audio paths.Path) (*MeasureLTCOffsetResult, error) {
	t.Helper()
	suite := &testsuite.WorkflowTestSuite{}
	env := suite.NewTestActivityEnvironment()
	env.RegisterActivity(Audio.MeasureLTCOffset)
	value, err := env.ExecuteActivity(Audio.MeasureLTCOffset, MeasureLTCOffsetInput{VideoFile: video, AudioFile: audio})
	if err != nil {
		return nil, err
	}
	result := &MeasureLTCOffsetResult{}
	require.NoError(t, value.Get(result))
	return result, nil
}

func ltcTestFile(name string) paths.Path {
	return paths.MustParse("./testdata/generated/ltc_" + name)
}

func TestMeasureLTCOffset(t *testing.T) {
	video := testutils.GenerateVideoFileWithTimecode(ltcTestFile("video.mxf"), ltcTestTimecode, 2, 25)

	for name, offset := range map[string]int{
		"audio starts later":   12345,
		"audio starts earlier": -54321,
	} {
		t.Run(name, func(t *testing.T) {
			start := ltcTestStart + offset
			audio := testutils.WriteWAV(ltcTestFile("audio.wav"), testutils.GenerateLTC(float64(start), 5, 10000, 1),
				"-metadata", fmt.Sprintf("time_reference=%d", start-2400), "-write_bext", "1")

			result, err := measureLTCOffset(t, video, audio)
			require.NoError(t, err)
			assert.InDelta(t, offset, result.OffsetSamples, 2)
			assert.Equal(t, ltcTestTimecode, result.VideoStart)
			require.NotNil(t, result.CurrentMethodOffset)
			assert.Equal(t, offset, *result.CurrentMethodOffset)
		})
	}
}

func TestMeasureLTCOffset_AcrossMidnight(t *testing.T) {
	video := testutils.GenerateVideoFileWithTimecode(ltcTestFile("video_midnight.mxf"), "23:59:59:00", 2, 25)
	audio := testutils.WriteWAV(ltcTestFile("audio_midnight.wav"), testutils.GenerateLTC(48000, 5, 10000, 1))

	result, err := measureLTCOffset(t, video, audio)
	require.NoError(t, err)
	assert.InDelta(t, 2*48000, result.OffsetSamples, 2)
	assert.Equal(t, "00:00:01:00", result.AudioStart)
	assert.Nil(t, result.CurrentMethodOffset, "the WAV has no time reference")
}

func TestMeasureLTCOffset_MissingTimecodeIsNotRetried(t *testing.T) {
	video := testutils.GenerateVideoFileWithTimecode(ltcTestFile("video.mxf"), ltcTestTimecode, 2, 25)
	silent := testutils.WriteWAV(ltcTestFile("audio_silent.wav"), make([]int16, 5*48000))
	audio := testutils.WriteWAV(ltcTestFile("audio_plain.wav"), testutils.GenerateLTC(ltcTestStart, 5, 10000, 1))

	for name, tc := range map[string]struct {
		video, audio paths.Path
		errorType    string
	}{
		"audio": {video, silent, "ltc_not_found"},
		// A WAV stands in for a video without a timecode.
		"video": {silent, audio, "video_timecode_not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := measureLTCOffset(t, tc.video, tc.audio)
			var appErr *temporal.ApplicationError
			require.ErrorAs(t, err, &appErr)
			assert.True(t, appErr.NonRetryable())
			assert.Equal(t, tc.errorType, appErr.Type())
		})
	}
}

func TestMeasureLTCOffset_IsRegisteredOnTheAudioQueue(t *testing.T) {
	assert.Contains(t, GetMethodNames(Audio), "MeasureLTCOffset")
	assert.Equal(t, environment.GetAudioQueue(), GetQueueForActivity(Audio.MeasureLTCOffset))
}
