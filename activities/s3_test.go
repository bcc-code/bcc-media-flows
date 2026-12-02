package activities

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
)

func TestRcloneLocation(t *testing.T) {
	tests := []struct {
		location   string
		fs, remote string
	}{
		{"s3://transcriber-temp/run1/a.wav", "garage:", "transcriber-temp/run1/a.wav"},
		{"s3://bucket/key", "garage:", "bucket/key"},
		{"/mnt/temp/workflows/run1/a.wav", "isilon:", "temp/workflows/run1/a.wav"},
		{"/mnt/isilon/Production/aux/a.srt", "isilon:", "isilon/Production/aux/a.srt"},
		{"isilon:temp/workflows/run1/a.wav", "isilon:", "temp/workflows/run1/a.wav"},
		{"lucid:lucidlink/out/a.srt", "lucid:", "lucidlink/out/a.srt"},
	}
	for _, test := range tests {
		t.Run(test.location, func(t *testing.T) {
			fs, remote, err := rcloneLocation(test.location)
			require.NoError(t, err)
			assert.Equal(t, test.fs, fs)
			assert.Equal(t, test.remote, remote)
		})
	}
}

func TestRcloneLocationRejectsBadLocations(t *testing.T) {
	for _, location := range []string{"s3://", "s3://bucket", "s3://bucket/", "s3:///key", "/nowhere/a.wav"} {
		t.Run(location, func(t *testing.T) {
			_, _, err := rcloneLocation(location)
			require.Error(t, err)
			var appErr *temporal.ApplicationError
			require.ErrorAs(t, err, &appErr)
			assert.True(t, appErr.NonRetryable())
		})
	}
}

func TestS3Helpers(t *testing.T) {
	assert.Equal(t, "s3://transcriber-temp/workflows/run1", TranscriberS3Folder("run1"))
	assert.Equal(t, "a.wav.srt", S3Base("s3://transcriber-temp/run1/a.wav.srt"))
}
