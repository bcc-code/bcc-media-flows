package wfutils

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/bcc-code/bcc-media-flows/services/notifications"
	"github.com/bcc-code/bcc-media-flows/services/rclone"
	"github.com/bcc-code/bcc-media-flows/services/telegram"
	"go.temporal.io/sdk/temporal"

	"github.com/bcc-code/bcc-media-flows/activities"
	"github.com/bcc-code/bcc-media-flows/environment"
	"github.com/bcc-code/bcc-media-flows/paths"
	"go.temporal.io/sdk/workflow"
)

func CreateFolder(ctx workflow.Context, destination paths.Path) error {
	return Execute(ctx, activities.Util.CreateFolder, activities.CreateFolderInput{
		Destination: destination,
	}).Wait(ctx)
}

func StandardizeFileName(ctx workflow.Context, file paths.Path) (paths.Path, error) {
	result, err := Execute(ctx, activities.Util.StandardizeFileName, activities.FileInput{
		Path: file,
	}).Result(ctx)
	if err != nil {
		return file, err
	}
	return result.Path, err
}

func MoveFile(ctx workflow.Context, source, destination paths.Path, priority rclone.Priority) error {
	external := source.OnExternalDrive() || destination.OnExternalDrive()

	if external {
		return RcloneMoveFile(ctx, source, destination, priority)
	} else {
		return Execute(ctx, activities.Util.MoveFile, activities.MoveFileInput{
			Source:      source,
			Destination: destination,
		}).Wait(ctx)
	}
}

func CopyFile(ctx workflow.Context, source, destination paths.Path) error {
	external := source.OnExternalDrive() || destination.OnExternalDrive()
	if external {
		return RcloneCopyFile(ctx, source, destination, rclone.PriorityNormal)
	} else {
		return Execute(ctx, activities.Util.CopyFile, activities.MoveFileInput{
			Source:      source,
			Destination: destination,
		}).Wait(ctx)
	}
}

func CopyToFolder(ctx workflow.Context, file, folder paths.Path, priority rclone.Priority) (paths.Path, error) {
	newPath := folder.Append(file.Base())
	err := CopyFile(ctx, file, newPath)
	return newPath, err
}

func MoveToFolder(ctx workflow.Context, file, folder paths.Path, priority rclone.Priority) (paths.Path, error) {
	newPath := folder.Append(file.Base())
	err := MoveFile(ctx, file, newPath, priority)
	return newPath, err
}

func WriteFile(ctx workflow.Context, file paths.Path, data []byte) error {
	return Execute(ctx, activities.Util.WriteFile, activities.WriteFileInput{
		Path: file,
		Data: data,
	}).Wait(ctx)
}

// WriteJson writes data to file as JSON.
func WriteJson(ctx workflow.Context, file paths.Path, data any) error {
	marshalled, err := MarshalJson(ctx, data)
	if err != nil {
		return err
	}
	return WriteFile(ctx, file, marshalled)
}

func ReadFile(ctx workflow.Context, file paths.Path) ([]byte, error) {
	return Execute(ctx, activities.Util.ReadFile, activities.FileInput{
		Path: file,
	}).Result(ctx)
}

func ListFiles(ctx workflow.Context, path paths.Path) (paths.Files, error) {
	return Execute(ctx, activities.Util.ListFiles, activities.FileInput{
		Path: path,
	}).Result(ctx)
}

func UnmarshalJSONFile[T any](ctx workflow.Context, file paths.Path) (*T, error) {
	res, err := ReadFile(ctx, file)
	if err != nil {
		return nil, err
	}

	return UnmarshalJson[T](ctx, res)
}

func DeletePath(ctx workflow.Context, path paths.Path) error {
	return Execute(ctx, activities.Util.DeletePath, activities.DeletePathInput{
		Path: path,
	}).Wait(ctx)
}

func DeletePathRecursively(ctx workflow.Context, path paths.Path) error {
	return Execute(ctx, activities.Util.DeletePath, activities.DeletePathInput{
		RemoveAll: true,
		Path:      path,
	}).Wait(ctx)
}

func GetWorkflowLucidLinkOutputFolder(ctx workflow.Context, root string) paths.Path {
	info := workflow.GetInfo(ctx)
	date := workflow.Now(ctx)

	path := paths.New(
		paths.LucidLinkDrive,
		filepath.Join(
			root,
			fmt.Sprintf("%d/%d/%d", date.Year(), date.Month(), date.Day()),
			info.OriginalRunID,
		),
	)

	return path
}

func GetWorkflowIsilonOutputFolder(ctx workflow.Context, root string) (paths.Path, error) {
	info := workflow.GetInfo(ctx)
	date := workflow.Now(ctx)

	path := paths.New(
		paths.IsilonDrive,
		filepath.Join(root, date.Format("2006/01/02"), info.OriginalRunID),
	)

	return path, CreateFolder(ctx, path)
}

// GetIsilonExportFolder is where a finished export is delivered for humans to pick
// up, so it is named after the title rather than the run alone.
func GetIsilonExportFolder(ctx workflow.Context, safeTitle string) paths.Path {
	date := workflow.Now(ctx)
	id := workflow.GetInfo(ctx).OriginalRunID

	return paths.New(
		paths.IsilonDrive,
		filepath.Join("Export", date.Format("2006-01"), safeTitle+"-"+id),
	)
}

func GetWorkflowMastersOutputFolder(ctx workflow.Context) (paths.Path, error) {
	return GetWorkflowIsilonOutputFolder(ctx, "Production/masters")
}

func GetWorkflowRawOutputFolder(ctx workflow.Context) (paths.Path, error) {
	return GetWorkflowIsilonOutputFolder(ctx, "Production/raw")
}

func GetWorkflowAuxOutputFolder(ctx workflow.Context) (paths.Path, error) {
	return GetWorkflowIsilonOutputFolder(ctx, "Production/aux")
}

func GetWorkflowTempFolder(ctx workflow.Context) (paths.Path, error) {
	info := workflow.GetInfo(ctx)

	var path paths.Path
	err := workflow.SideEffect(ctx, func(ctx workflow.Context) any {
		return paths.MustParse(filepath.Join(environment.GetTempMountPrefix(), "workflows", info.OriginalRunID))
	}).Get(&path)

	if err != nil {
		return path, err
	}

	return path, CreateFolder(ctx, path)
}

func IsImage(ctx workflow.Context, file paths.Path) (bool, error) {
	mimeType, err := Execute(ctx, activities.Util.GetMimeType, activities.AnalyzeFileParams{
		FilePath: file,
	}).Result(ctx)
	if err != nil {
		return false, err
	}
	return strings.HasPrefix(*mimeType, "image"), nil
}

func FileExists(ctx workflow.Context, file paths.Path) (bool, error) {
	return Execute(ctx, activities.Util.FileExists, activities.FileInput{
		Path: file,
	}).Result(ctx)
}

func RcloneCheckFileExists(ctx workflow.Context, file paths.Path) (bool, error) {
	return Execute(ctx, activities.Util.RcloneCheckFileExists, activities.RcloneSingleFileInput{
		File: file,
	}).Result(ctx)
}

func RcloneWaitForFileExists(ctx workflow.Context, file paths.Path, retries int) error {
	for i := 0; i < retries; i++ {
		exists, err := RcloneCheckFileExists(ctx, file)
		if err != nil {
			return err
		}

		if exists {
			return nil
		}

		err = workflow.Sleep(ctx, time.Second*30)
		if err != nil {
			return err
		}
	}

	return fmt.Errorf("could not find file %s with retries %d", file, retries)

}

// FileExistsErrorType is the application error type RcloneWaitForFileGone returns
// when the file is still there after all retries.
const FileExistsErrorType = "FILE_EXISTS"

// IsFileExistsError reports whether err is the error RcloneWaitForFileGone returns
// when the file never went away.
func IsFileExistsError(err error) bool {
	var appErr *temporal.ApplicationError
	return errors.As(err, &appErr) && appErr.Type() == FileExistsErrorType
}

func RcloneWaitForFileGone(ctx workflow.Context, file paths.Path, notificationChannel telegram.Chat, retries int) error {
	fileExists := true

	template := &notifications.Simple{}
	msg, _ := telegram.NewMessage(notificationChannel, template)

	for i := 0; i < retries; i++ {
		exists, err := RcloneCheckFileExists(ctx, file)
		if err != nil {
			return err
		}

		if !exists {
			// The file does not exist, so we can continue with upload
			fileExists = false
			break
		}

		template.Message = fmt.Sprintf("⚠️ File ```%s``` still exists, retrying in one minute (%d/%d)", file.Rclone(), i+1, retries)
		if err := msg.UpdateWithTemplate(template); err != nil {
			workflow.GetLogger(ctx).Error("Failed to update telegram message", "error", err)
		}
		msg = SendTelegramMessage(ctx, msg)

		if err := workflow.Sleep(ctx, time.Minute); err != nil {
			return err
		}
	}

	if fileExists {
		return temporal.NewNonRetryableApplicationError("File already exists", FileExistsErrorType, nil)
	}

	return nil
}

func RcloneCopyFile(ctx workflow.Context, source, destination paths.Path, priority rclone.Priority) error {
	return RcloneCopyFileWithNotifications(ctx, source, destination, priority, nil)
}

func RcloneCopyFileWithNotifications(ctx workflow.Context, source, destination paths.Path, priority rclone.Priority, notificationOptions *activities.TelegramNotificationOptions) error {
	jobID, err := Execute(ctx, activities.Util.RcloneCopyFile, activities.RcloneFileInput{
		Source:      source,
		Destination: destination,
		Priority:    priority,
	}).Result(ctx)
	if err != nil {
		return err
	}
	success, err := Execute(ctx, activities.Util.RcloneWaitForJob, activities.RcloneWaitForJobInput{
		JobID:               jobID,
		NotificationOptions: notificationOptions,
	}).Result(ctx)
	if err != nil {
		return err
	}
	if !success {
		return errors.New("rclone job failed")
	}
	return nil
}

// S3CopyFile copies one file to, from or within S3 and waits for it. Either side is
// an s3://bucket/key URL or a path paths.Parse accepts
func S3CopyFile(ctx workflow.Context, source, destination string, priority rclone.Priority) error {
	jobID, err := Execute(ctx, activities.Util.S3CopyFile, activities.S3CopyFileInput{
		Source:      source,
		Destination: destination,
		Priority:    priority,
	}).Result(ctx)
	if err != nil {
		return err
	}
	success, err := Execute(ctx, activities.Util.RcloneWaitForJob, activities.RcloneWaitForJobInput{JobID: jobID}).Result(ctx)
	if err != nil {
		return err
	}
	if !success {
		return fmt.Errorf("copying %s to %s: rclone job failed", source, destination)
	}
	return nil
}

func RcloneMoveFile(ctx workflow.Context, source, destination paths.Path, priority rclone.Priority) error {
	jobID, err := Execute(ctx, activities.Util.RcloneMoveFile, activities.RcloneFileInput{
		Source:      source,
		Destination: destination,
		Priority:    priority,
	}).Result(ctx)
	if err != nil {
		return err
	}
	success, err := Execute(ctx, activities.Util.RcloneWaitForJob, activities.RcloneWaitForJobInput{JobID: jobID}).Result(ctx)
	if err != nil {
		return err
	}
	if !success {
		return errors.New("rclone job failed")
	}
	return nil
}

func RcloneCopyDir(ctx workflow.Context, source, destination string, priority rclone.Priority) error {
	jobID, err := Execute(ctx, activities.Util.RcloneCopyDir, activities.RcloneCopyDirInput{
		Source:      source,
		Destination: destination,
		Priority:    priority,
	}).Result(ctx)
	if err != nil {
		return err
	}
	success, err := Execute(ctx, activities.Util.RcloneWaitForJob, activities.RcloneWaitForJobInput{
		JobID: jobID,
	}).Result(ctx)
	if err != nil {
		return err
	}
	if !success {
		return errors.New("rclone job failed")
	}
	return nil
}

func RcloneListFiles(ctx workflow.Context, folder paths.Path) ([]rclone.RcloneFile, error) {
	return Execute(ctx, activities.Util.RcloneListFiles, activities.RcloneListFilesInput{
		Folder: folder,
	}).Result(ctx)
}
