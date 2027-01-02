package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"github.com/jwillson/nautikon/internal/run"
)

// access says whether QEMU can get to the folder with the machines' disks. It has a
// user of its own, and many systems close home folders to others.
func (h *Host) access(ctx context.Context) error {
	qemu, known, err := h.libvirt.QEMU(ctx)
	if err != nil || !known {
		return err
	}
	// The path can have links in it, and both ways have to be open.
	dir := h.site.Host.Images
	target, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	var folders []string
	for _, path := range []string{dir, target} {
		for ; path != "/"; path = filepath.Dir(path) {
			if !slices.Contains(folders, path) {
				folders = append(folders, path)
			}
		}
	}
	slices.Sort(folders)

	groups := append(moreGroups(qemu.UID), qemu.GID)
	text := ""
	for _, folder := range folders {
		open, err := lets(folder, qemu.UID, groups)
		if err != nil {
			return err
		}
		if !open {
			text += fmt.Sprintf("\n  setfacl -m u:%d:x %s", qemu.UID, run.Quote(folder))
		}
	}
	if text != "" {
		return fmt.Errorf("QEMU runs as the user %d, which can't get to %s. To let that user through, and nobody else:%s", qemu.UID, dir, text)
	}
	return nil
}

// moreGroups returns the groups that a user is in besides its own.
func moreGroups(uid int) []int {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return nil
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil
	}
	var groups []int
	for _, id := range ids {
		if n, err := strconv.Atoi(id); err == nil {
			groups = append(groups, n)
		}
	}
	return groups
}

// lets says whether a folder lets a user through, by the rules in acl(5).
func lets(folder string, uid int, groups []int) (bool, error) {
	const enter = 1
	var s syscall.Stat_t
	if err := syscall.Stat(folder, &s); err != nil {
		return false, &fs.PathError{Op: "stat", Path: folder, Err: err}
	}
	owner, group, others := s.Mode>>6&enter != 0, s.Mode>>3&enter != 0, s.Mode&enter != 0
	if uid == 0 {
		return true, nil
	}
	if uid == int(s.Uid) {
		return owner, nil
	}
	owns := slices.Contains(groups, int(s.Gid))
	acl := make([]byte, 64<<10)
	n, err := syscall.Getxattr(folder, "system.posix_acl_access", acl)
	if err != nil || s.Mode&0o070 == 0 { // there is none, or Linux ignores it
		if owns {
			return group, nil
		}
		return others, nil
	}

	// After 4 bytes, the list has entries with a kind, rights and an ID. The group's
	// bits in the mode limit all of them.
	const (
		oneUser     = 0x02
		owningGroup = 0x04
		oneGroup    = 0x08
	)
	in, may := false, false
	for entry := range slices.Chunk(acl[4:n], 8) {
		kind, id := binary.LittleEndian.Uint16(entry), int(binary.LittleEndian.Uint32(entry[4:]))
		right := group && binary.LittleEndian.Uint16(entry[2:])&enter != 0
		switch {
		case kind == oneUser && id == uid:
			return right, nil
		case kind == owningGroup && owns, kind == oneGroup && slices.Contains(groups, id):
			in, may = true, may || right
		}
	}
	if in {
		return may, nil
	}
	return others, nil
}
