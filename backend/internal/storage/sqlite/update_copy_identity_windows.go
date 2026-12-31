package sqlite

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	updateCopyIdentitySupported = true
	volumeNameGUID              = 0x1
	// Windows counts 100-nanosecond steps from 1601; this many of them lead to 1970.
	unixEpochFileTime = 116444736000000000
)

var getDiskFreeSpaceEx = windows.GetDiskFreeSpaceEx

func statUpdateCopyFile(path string) (updateCopyFile, error) {
	handle, err := openUpdateCopyFile(path, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		return updateCopyFile{}, err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	return identifyUpdateCopyFile(handle)
}

func openUpdateCopyFile(path string, access, share uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

// identifyUpdateCopyFile reads every field from one open file. On Windows they mean:
//   - Device: the volume's GUID path and serial number. A network share has no GUID path.
//   - Inode: the NTFS file ID, which a file keeps until it is deleted. Its top 16 bits count reuse.
//   - Size: the end of the file, in bytes.
//   - Modified: LastWriteTime, when the contents changed, in Unix nanoseconds.
//   - Changed: ChangeTime, which also moves on renames, links and attribute changes, in Unix nanoseconds.
//
// Failures never wrap the Windows error: a share answers "path not found", which reads as a missing file.
func identifyUpdateCopyFile(handle windows.Handle) (updateCopyFile, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return updateCopyFile{}, errors.Errorf("%w: read file information: %v", errUpdateCopyIdentity, err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return updateCopyFile{}, errors.Errorf("%w: it is a folder, a link or a junction", errUpdateCopyIdentity)
	}
	if info.NumberOfLinks != 1 {
		return updateCopyFile{}, errors.Errorf("%w: it has %d hard links", errUpdateCopyIdentity, info.NumberOfLinks)
	}
	var basic struct {
		CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
		FileAttributes, _                                       uint32
	}
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return updateCopyFile{}, errors.Errorf("%w: read change time: %v", errUpdateCopyIdentity, err)
	}
	volume, err := updateCopyVolume(handle)
	if err != nil {
		return updateCopyFile{}, err
	}
	id := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	if id>>48 == 0 || id == math.MaxUint64 || basic.ChangeTime <= 0 {
		return updateCopyFile{}, errors.Errorf("%w: the volume reports no lasting file ID or change time", errUpdateCopyIdentity)
	}
	return updateCopyFile{
		Device: fmt.Sprintf("%s:%08x", volume, info.VolumeSerialNumber), Inode: id,
		Size:     int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow),
		Modified: info.LastWriteTime.Nanoseconds(), Changed: (basic.ChangeTime - unixEpochFileTime) * 100,
	}, nil
}

func updateCopyVolume(handle windows.Handle) (string, error) {
	var fileSystem [windows.MAX_PATH + 1]uint16
	if err := windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, nil, &fileSystem[0], uint32(len(fileSystem))); err != nil {
		return "", errors.Errorf("%w: read file system: %v", errUpdateCopyIdentity, err)
	}
	finalPath := make([]uint16, windows.MAX_LONG_PATH)
	length, err := windows.GetFinalPathNameByHandle(handle, &finalPath[0], windows.MAX_LONG_PATH, volumeNameGUID)
	if err != nil {
		return "", errors.Errorf("%w: it is not on a local volume: %v", errUpdateCopyIdentity, err)
	}
	if length >= windows.MAX_LONG_PATH {
		return "", errors.Errorf("%w: its path is too long", errUpdateCopyIdentity)
	}
	return localNTFSVolume(windows.UTF16ToString(fileSystem[:]), windows.UTF16ToString(finalPath))
}

func localNTFSVolume(fileSystem, finalPath string) (string, error) {
	if fileSystem != "NTFS" {
		return "", errors.Errorf("%w: only NTFS volumes are trusted, this one is %q", errUpdateCopyIdentity, fileSystem)
	}
	volume, _, found := strings.Cut(finalPath, `}\`)
	if !found || !strings.HasPrefix(volume, `\\?\Volume{`) {
		return "", errors.Errorf("%w: it is not on a local volume", errUpdateCopyIdentity)
	}
	return volume + "}", nil
}

func updateCopyFreeSpace(path string) (int64, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var available uint64
	if err := getDiskFreeSpaceEx(name, &available, nil, nil); err != nil {
		return 0, err
	}
	if available > math.MaxInt64 {
		return 0, errors.New("available filesystem byte count exceeds the supported range")
	}
	return int64(available), nil
}

// removeUpdateCopyFile deletes the open file it identified, so no other file can take its name in between.
// Sharing nothing makes the open fail while another program has the copy open.
func removeUpdateCopyFile(path string, expected updateCopyFile) error {
	if _, err := updateCopyFreeSpace(filepath.Dir(path)); err != nil {
		return errors.Errorf("kept %s because the free space could not be read: %v", path, err)
	}
	handle, err := openUpdateCopyFile(path, windows.DELETE|windows.FILE_READ_ATTRIBUTES, 0)
	if err != nil {
		return errors.Errorf("kept %s because it could not be opened alone: %w", path, err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	current, err := identifyUpdateCopyFile(handle)
	if err != nil {
		return errors.Errorf("kept %s: %w", path, err)
	}
	if current != expected {
		return errors.Errorf("kept %s: %w", path, errUpdateCopyMismatch)
	}
	deleteFile := byte(1)
	if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &deleteFile, 1); err != nil {
		return errors.Errorf("kept %s: %w", path, err)
	}
	return nil
}
