package libvirt

import (
	"context"
	"encoding/xml"
	"fmt"
	"slices"
)

// UEFI says whether the host has UEFI firmware for machines like those of nautikon. It
// is an error if the host can't run such machines at all, for example without KVM.
func (h Host) UEFI(ctx context.Context) (bool, error) {
	text, err := h.virsh(ctx, nil, "domcapabilities", "--virttype", "kvm", "--machine", "q35", "--arch", "x86_64")
	if err != nil {
		return false, err
	}
	var answer struct {
		Enums []struct {
			Name   string   `xml:"name,attr"`
			Values []string `xml:"value"`
		} `xml:"os>enum"`
	}
	if err := xml.Unmarshal([]byte(text), &answer); err != nil {
		return false, fmt.Errorf("virsh domcapabilities: %w", err)
	}
	for _, e := range answer.Enums {
		if e.Name == "firmware" && slices.Contains(e.Values, "efi") {
			return true, nil
		}
	}
	return false, nil
}

// User is a user on the host, and its group.
type User struct{ UID, GID int }

// QEMU returns the user that machines run as, if libvirt says so.
func (h Host) QEMU(ctx context.Context) (u User, known bool, err error) {
	text, err := h.virsh(ctx, nil, "capabilities")
	if err != nil {
		return User{}, false, err
	}
	var answer struct {
		Models []struct {
			Name   string `xml:"model"`
			Labels []struct {
				Type string `xml:"type,attr"`
				Text string `xml:",chardata"` // such as +64055:+992
			} `xml:"baselabel"`
		} `xml:"host>secmodel"`
	}
	if err := xml.Unmarshal([]byte(text), &answer); err != nil {
		return User{}, false, fmt.Errorf("virsh capabilities: %w", err)
	}
	for _, m := range answer.Models {
		for _, l := range m.Labels {
			if m.Name == "dac" && l.Type == "kvm" {
				_, err := fmt.Sscanf(l.Text, "+%d:+%d", &u.UID, &u.GID)
				return u, err == nil, err
			}
		}
	}
	return User{}, false, nil
}
