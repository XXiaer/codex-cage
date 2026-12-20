package desktopclient

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/internal/mounts"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// Resolve both sides of the sharing boundary. A profile or retained backup
// can be reached through a Windows junction even if its saved path looks
// unrelated to the requested project.
func PrivateProjectDirectories(profile string) ([]string, error) {
	directories, err := storagepath.Private(profile)
	if err != nil {
		return nil, err
	}
	directories = append(directories, profile)
	for _, directory := range directories {
		physical, err := storagepath.Physical(directory)
		if os.IsNotExist(err) {
			// A detached backup drive still reserves its recorded location.
			continue
		}
		if err != nil {
			return nil, err
		}
		if !paths.Equal(physical, directory) {
			directories = append(directories, physical)
		}
	}
	return directories, nil
}

func validateHostProjectData(root, profile string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	defaultProfile := filepath.Join(home, ".claude-cage")
	// Independent profiles also protect disks and backups of the default workload.
	if !paths.Equal(profile, defaultProfile) {
		private, err := PrivateProjectDirectories(defaultProfile)
		if err != nil {
			return err
		}
		for _, dir := range private {
			if storagepath.Overlap(root, dir) {
				return errors.New("Cage 配置、环境存储及备份不能共享")
			}
		}
	}
	refs := mounts.Refs(paths.Host(home), "", paths.Host(defaultProfile))
	if _, unsafe := mounts.UnsafeLocation(paths.Host(root), refs); unsafe {
		return errors.New("请选择具体项目，不要共享主目录、Cage 配置或包含配置的上级目录")
	}
	if _, unsafe := mounts.GitDirShare(paths.Host(root)); unsafe {
		return errors.New("请选择项目根目录，不要共享 Git 等版本控制元数据目录")
	}
	return nil
}
