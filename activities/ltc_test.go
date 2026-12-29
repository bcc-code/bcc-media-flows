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
	previous := ltcWindowSeconds
	ltcWindowSeconds = 4
	t.Cleanup(func() { ltcWindowSeconds = previous })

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
	video := testutils.GenerateLTCVideo(ltcTestFile("video.mxf"), ltcTestTimecode, "12",
		testutils.GenerateLTC(ltcTestStart, 12, 10000, 1))

	for name, tc := range map[string]struct {
		offset, speed float64
		drift         int
	}{
		"audio starts later":   {offset: 12345, speed: 1},
		"audio starts earlier": {offset: -54321, speed: 1},
		// The second window starts 8 s in, where 0.1% is 384 samples.
		"audio clock drifts": {offset: 12345, speed: 1.001, drift: 384},
	} {
		t.Run(name, func(t *testing.T) {
			start := ltcTestStart + tc.offset
			audio := testutils.WriteWAV(ltcTestFile("audio.wav"), testutils.GenerateLTC(start, 12, 10000, tc.speed),
				"-metadata", fmt.Sprintf("time_reference=%d", int(start)-2400), "-write_bext", "1")

			result, err := measureLTCOffset(t, video, audio)
			require.NoError(t, err)

			// Within a window the drift moves the median by up to 0.1% of 4 s.
			assert.InDelta(t, tc.offset, result.OffsetSamples, 3+float64(tc.drift)/2)
			assert.Equal(t, 2, result.VideoLTCTrack)
			assert.Equal(t, ltcTestTimecode, result.VideoStart)
			assert.Equal(t, ltcTestTimecode, result.EmbeddedTimecode)
			require.NotNil(t, result.EmbeddedDifference)
			assert.InDelta(t, 0, *result.EmbeddedDifference, 3)
			require.NotNil(t, result.CurrentMethodOffset)
			assert.InDelta(t, tc.offset, *result.CurrentMethodOffset, 1)
			require.NotNil(t, result.DriftSamples)
			assert.InDelta(t, tc.drift, *result.DriftSamples, 4)
			assert.Equal(t, 8, result.DriftSeconds)
		})
	}
}

func TestMeasureLTCOffset_VideoWithoutLTCUsesEmbeddedTimecode(t *testing.T) {
	video := testutils.GenerateLTCVideo(ltcTestFile("video_plain.mxf"), ltcTestTimecode, "5", nil)
	audio := testutils.WriteWAV(ltcTestFile("audio_plain.wav"), testutils.GenerateLTC(ltcTestStart+4800, 5, 10000, 1))

	result, err := measureLTCOffset(t, video, audio)
	require.NoError(t, err)
	assert.InDelta(t, 4800, result.OffsetSamples, 3)
	assert.Zero(t, result.VideoLTCTrack)
	assert.Equal(t, ltcTestTimecode, result.VideoStart)
	assert.Nil(t, result.EmbeddedDifference)
	assert.Nil(t, result.CurrentMethodOffset, "the WAV has no time reference")
	assert.Nil(t, result.DriftSamples)
}

func TestMeasureLTCOffset_AudioWithoutLTCIsNotRetried(t *testing.T) {
	video := testutils.GenerateLTCVideo(ltcTestFile("video_plain2.mxf"), ltcTestTimecode, "5", nil)
	audio := testutils.WriteWAV(ltcTestFile("audio_silent.wav"), make([]int16, 5*48000))

	_, err := measureLTCOffset(t, video, audio)
	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	assert.True(t, appErr.NonRetryable())
	assert.Equal(t, "ltc_not_found", appErr.Type())
}

func TestMeasureLTCOffset_IsRegisteredOnTheAudioQueue(t *testing.T) {
	assert.Contains(t, GetMethodNames(Audio), "MeasureLTCOffset")
	assert.Equal(t, environment.GetAudioQueue(), GetQueueForActivity(Audio.MeasureLTCOffset))
}
