//go:build !linux

package vpsdisk

import "errors"

// VPS disks need Linux (on Windows, the agent runs inside WSL).

var errNotLinux = errors.New("VPS disks need Linux")

type Store struct{ Dir, Image string }

var ErrNoXFS = errNotLinux

func Clone(src, dst string) error                           { return errNotLinux }
func CanReflink(dir string) error                           { return errNotLinux }
func Freeze(mnt string) (func(), error)                     { return nil, errNotLinux }
func Thaw(mnt string)                                       {}
func Photo(image, mnt, out string) error                    { return errNotLinux }
func Extents(path string) ([]Extent, error)                 { return nil, errNotLinux }
func Mounted(dir string) bool                               { return false }
func MountSource(dir string) (string, error)                { return "", errNotLinux }
func ReadOnly(dir string) bool                              { return false }
func Repair(image string) (string, error)                   { return "", errNotLinux }
func CreateImage(path string, sizeMB int) error             { return errNotLinux }
func MountImage(image, mnt string) error                    { return errNotLinux }
func MountDevice(dev, mnt string) error                     { return errNotLinux }
func Unmount(mnt string) error                              { return nil }
func LazyUnmount(mnt string) error                          { return nil }
func OpenStore(stateDir string, sizeGB int) (*Store, error) { return nil, errNotLinux }
func (s *Store) FreeMB() int                                { return 0 }
func UsedMB(path string) int                                { return 0 }
