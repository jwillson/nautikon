package repository

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// Update brings a site's repository to another release, or to another site
// file. The old ones tell what nautikon wrote last. Whatever differs from that
// was changed by hand.
type Update struct {
	OldSite, Site       *site.Site
	OldRelease, Release string
	Secrets             map[string][]byte // only those that the repository doesn't have are added
	Overwrite           []string          // files that lose the change made by hand
}

// Changes are the names of files that an update dealt with.
type Changes struct {
	Written, Removed []string
	Kept             []string // changed by hand, and the same in both releases
	Missing          []string // as Write returns them
}

// file is a file as git knows it.
type file struct {
	data       string
	executable bool
}

// Apply changes the files in dir, and commits nothing. If a change made by hand
// is in the way, it shows all of them and changes nothing.
func (u Update) Apply(ctx context.Context, dir string) (*Changes, error) {
	if err := clean(ctx, dir); err != nil {
		return nil, err
	}
	// Nothing that is done here leaves the folder, even through a link.
	live, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = live.Close() }() //nolint:errcheck // only files that were read are open
	if err := sameSite(live, u.OldSite.Name); err != nil {
		return nil, err
	}

	temp, err := os.MkdirTemp("", "nautikon-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(temp) }() //nolint:errcheck // the system clears it too
	old, _, err := made(u.OldSite, u.OldRelease, filepath.Join(temp, "old"))
	if err != nil {
		return nil, fmt.Errorf("the old release: %w", err)
	}
	wanted, reads, err := made(u.Site, u.Release, filepath.Join(temp, "new"))
	if err != nil {
		return nil, err
	}

	changes := &Changes{}
	was, is := map[string]file{}, map[string]file{} // what is in the way
	asked := map[string]bool{}
	for _, name := range u.Overwrite {
		asked[name] = true
	}
	names := maps.Clone(old)
	maps.Copy(names, wanted)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		before, hadBefore := old[name]
		want, wants := wanted[name]
		now, there, err := read(live, name)
		if err != nil {
			return nil, err
		}
		untouched := there == hadBefore && now == before
		// An older nautikon didn't write every file of the site.
		isNew := !there && strings.HasPrefix(name, "site/")
		switch {
		case there == wants && now == want:
			continue
		case untouched || isNew:
		case asked[name]:
			delete(asked, name)
		case hadBefore == wants && before == want:
			changes.Kept = append(changes.Kept, name)
			continue
		default:
			was[name], is[name] = before, now
			continue
		}
		if wants {
			changes.Written = append(changes.Written, name)
		} else {
			changes.Removed = append(changes.Removed, name)
		}
	}
	if len(was) > 0 {
		return nil, inTheWay(ctx, filepath.Join(temp, "diff"), was, is)
	}
	for _, name := range slices.Sorted(maps.Keys(asked)) {
		return nil, fmt.Errorf("%s has no change that is in the way", name)
	}
	for name, data := range u.Secrets {
		if _, there, err := read(live, name); err != nil {
			return nil, err
		} else if !there {
			wanted[name] = file{data: string(data)}
			changes.Written = append(changes.Written, name)
		}
	}
	slices.Sort(changes.Written)

	for _, name := range changes.Written {
		if err := replace(live, name, wanted[name]); err != nil {
			return nil, fmt.Errorf("%w. git can undo what was written so far", err)
		}
	}
	for _, name := range changes.Removed {
		if err := live.Remove(filepath.FromSlash(name)); err != nil {
			return nil, fmt.Errorf("%w. git can undo what was written so far", err)
		}
	}
	for _, name := range reads {
		if _, there, err := read(live, name); err != nil {
			return nil, err
		} else if !there {
			changes.Missing = append(changes.Missing, name)
		}
	}
	return changes, nil
}

// clean makes sure that git can undo everything.
func clean(ctx context.Context, dir string) error {
	var prefix, status bytes.Buffer
	err := run.Run(ctx, run.Cmd{Args: []string{"git", "-C", dir, "rev-parse", "--show-prefix"}, Stdout: &prefix})
	if _, failed := errors.AsType[*run.ExitError](err); failed || err == nil && strings.TrimSpace(prefix.String()) != "" {
		return fmt.Errorf("%s is not the top folder of a git repository", dir)
	} else if err != nil {
		return err
	}
	if err := run.Run(ctx, run.Cmd{Args: []string{"git", "-C", dir, "status", "--porcelain"}, Stdout: &status}); err != nil {
		return err
	}
	if status.Len() > 0 {
		return fmt.Errorf("%s has changes that are not committed. Commit them first, so that git can undo the update", dir)
	}
	return nil
}

func sameSite(live *os.Root, name string) error {
	data, err := live.ReadFile("site/site.yaml")
	if err != nil {
		return err
	}
	var values struct {
		Data map[string]string `yaml:"data"`
	}
	if err := yaml.Load(data, &values); err != nil {
		return fmt.Errorf("site/site.yaml: %w", err)
	}
	// Without a name, somebody changed the file, and that is found later.
	if is := values.Data["SITE_NAME"]; is != "" && is != name {
		return fmt.Errorf("the repository belongs to the site %s, not to %s", is, name)
	}
	return nil
}

// made returns the files that Write makes, without those that belong to the
// running site, and the files of the site that are missing among them.
func made(s *site.Site, release, to string) (map[string]file, []string, error) {
	missing, err := Write(s, release, nil, to)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(to)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }() //nolint:errcheck // only files that were read are open
	files := map[string]file{}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(name, "own/") || siteOwned.MatchString(name) {
			return err
		}
		files[name], _, err = read(root, name)
		return err
	})
	return files, missing, err
}

func read(root *os.Root, name string) (f file, there bool, err error) {
	path := filepath.FromSlash(name)
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return file{}, false, nil
	} else if err != nil {
		return file{}, false, err
	}
	if !info.Mode().IsRegular() {
		return file{}, false, fmt.Errorf("%s is not an ordinary file", name)
	}
	data, err := root.ReadFile(path)
	// Windows doesn't know which files can be run.
	return file{string(data), runtime.GOOS != "windows" && info.Mode()&0o100 != 0}, true, err
}

func replace(root *os.Root, name string, f file) error {
	path := filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if f.executable {
		mode = 0o755
	}
	if err := root.WriteFile(path, []byte(f.data), mode); err != nil {
		return err
	}
	return root.Chmod(path, mode) // WriteFile leaves the mode of a file that is there
}

// inTheWay returns an error that shows what was changed by hand.
func inTheWay(ctx context.Context, temp string, was, is map[string]file) error {
	for side, files := range map[string]map[string]file{"release": was, "yours": is} {
		dir := filepath.Join(temp, side)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		for name, f := range files {
			if f == (file{}) {
				continue // it isn't there, or it is empty
			}
			if err := replace(root, name, f); err != nil {
				return errors.Join(err, root.Close())
			}
		}
		if err := root.Close(); err != nil {
			return err
		}
	}
	var diff bytes.Buffer
	err := run.Run(ctx, run.Cmd{
		Args:   []string{"git", "-C", temp, "diff", "--no-index", "--no-prefix", "--no-color", "--no-ext-diff", "release", "yours"},
		Stdout: &diff,
	})
	// It ends with 1 if there is a difference.
	if exit, ok := errors.AsType[*run.ExitError](err); err != nil && (!ok || exit.Code != 1) {
		return err
	}
	return fmt.Errorf(`these files were changed by hand, and the update would overwrite them. Nothing was changed:
  %s

Move each change to the site file or to own/, or give the file up with --overwrite <file>.

%s`, strings.Join(slices.Sorted(maps.Keys(was)), "\n  "), strings.TrimSpace(diff.String()))
}
