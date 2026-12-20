package workbench

import (
	"errors"

	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func (s *Server) validateStoragePlacement(directory string) error {
	target, err := storagepath.Physical(directory)
	if err != nil {
		return err
	}
	projects, err := s.projectPaths()
	if err != nil {
		return err
	}
	for _, project := range projects {
		physical, err := storagepath.Physical(project)
		if err != nil {
			return err
		}
		if storagepath.Overlap(physical, target) {
			return errors.New("环境存储目录与已共享的项目重叠，请选择项目以外的专用文件夹")
		}
	}
	return nil
}
