package activities

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/bcc-code/bcc-media-flows/paths"
	"github.com/bcc-code/bcc-media-flows/services/rclone"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
)

// S3Remote is the rclone remote that s3:// URLs are copied through
const S3Remote = "garage:"

const s3Scheme = "s3://"

var errInvalidS3URL = errors.New("s3 URL needs a bucket and a key")

// S3URL builds s3://bucket/key
func S3URL(bucket, key string) string {
	return s3Scheme + path.Join(bucket, key)
}

// S3Base is the file name of an s3:// URL
func S3Base(url string) string {
	return path.Base(strings.TrimPrefix(url, s3Scheme))
}

// rcloneLocation maps an s3://bucket/key URL, or a path paths.Parse accepts, to an
// rclone fs and remote
func rcloneLocation(location string) (string, string, error) {
	if !strings.HasPrefix(location, s3Scheme) {
		p, err := paths.Parse(location)
		if err != nil {
			return "", "", err
		}
		fs, remote := p.RcloneFsRemote()
		return fs, remote, nil
	}

	bucket, key, _ := strings.Cut(strings.TrimPrefix(location, s3Scheme), "/")
	key = strings.Trim(key, "/")
	if bucket == "" || key == "" {
		return "", "", temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("%s: %s", errInvalidS3URL, location), "invalid_s3_location", errInvalidS3URL)
	}
	return S3Remote, bucket + "/" + key, nil
}

// S3CopyFileInput takes an s3://bucket/key URL, or a path paths.Parse accepts, on
// either side. Pass a paths.Path as its Rclone() string: unlike Linux(), every drive
// has its own prefix there
type S3CopyFileInput struct {
	Source      string
	Destination string
	Priority    rclone.Priority
}

// S3CopyFile starts an rclone job that copies one file to, from or within S3, and
// returns its ID for RcloneWaitForJob
func (ua UtilActivities) S3CopyFile(ctx context.Context, input S3CopyFileInput) (int, error) {
	logger := activity.GetLogger(ctx)
	logger.Info("Starting S3CopyFile", "source", input.Source, "destination", input.Destination)

	srcFs, srcRemote, err := rcloneLocation(input.Source)
	if err != nil {
		return 0, fmt.Errorf("source: %w", err)
	}
	dstFs, dstRemote, err := rcloneLocation(input.Destination)
	if err != nil {
		return 0, fmt.Errorf("destination: %w", err)
	}

	priority := input.Priority
	if priority == (rclone.Priority{}) {
		priority = rclone.PriorityNormal
	}

	res, err := rclone.CopyFile(ctx, srcFs, srcRemote, dstFs, dstRemote, priority)
	if err != nil {
		return 0, err
	}
	return res.JobID, nil
}
