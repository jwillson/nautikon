package image

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Version is the version of an image with a folder of things that ktistes adds: the one of
// Kubernetes, and a checksum of the folder. So another folder makes another image.
func Version(kubernetes, folder string) (string, error) {
	all := sha256.New()
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var data []byte
		if d.Type() == fs.ModeSymlink { // it can lead to a file that is only in the image
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			data = []byte(target)
		} else if data, err = os.ReadFile(path); err != nil {
			return err
		}
		// Git keeps of the rights only whether a file can be run.
		_, err = fmt.Fprintf(all, "%q %o %x\n", name, info.Mode()&0o100, sha256.Sum256(data))
		return err
	})
	return fmt.Sprintf("%s-%x", kubernetes, all.Sum(nil)[:6]), err
}
