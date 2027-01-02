package cli

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/site"
)

func checkCommand() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check the site file and list the disks it would erase. Changes nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			text, err := summary(s)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(text)
			return err
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the file to check")
	return cmd
}

// summary says what the site file would build, and what it would erase.
func summary(s *site.Site) ([]byte, error) {
	machines := slices.Clone(s.ServiceMachines())
	for _, c := range s.InOrder() {
		machines = append(machines, c.Machines...)
	}
	size := 0
	for _, m := range machines {
		size += int(m.SystemDiskGiB + m.DataDiskGiB)
	}
	disks := map[site.Data][]site.MachineDisk{}
	for _, d := range s.Disks() {
		disks[d.Data] = append(disks[d.Data], d)
	}

	var out bytes.Buffer
	services := len(s.ServiceMachines())
	fmt.Fprintf(&out, "%s is in order: %d clusters with %d machines", s.Name, len(s.InOrder()), len(machines)-services)
	if services > 0 {
		fmt.Fprintf(&out, ", and %d with services for them", services)
	}
	fmt.Fprint(&out, ". Nothing was changed.\n\n")
	// Each cluster's disks can fit alone and not together. Only the host knows
	// how much room it has.
	fmt.Fprintf(&out, "The machines' own disks can grow to %d GiB together, in %s.\n\n", size, s.Host.Images)
	temporary := s.Temporary()
	addresses := append(slices.Collect(maps.Values(temporary.Addresses)), temporary.API)
	slices.SortFunc(addresses, func(a, b site.Address) int { return b.Compare(a.Addr) })
	words := make([]string, len(addresses))
	for i, a := range addresses {
		words[i] = a.String()
	}
	fmt.Fprintf(&out, "A temporary cluster installs the first one. Until it is gone, it has the highest addresses that belong to nobody:\n  %s\n\n", strings.Join(words, ", "))
	if len(disks[site.Erase]) == 0 {
		fmt.Fprint(&out, "Building it would erase no disk of the host.\n")
	} else {
		fmt.Fprint(&out, "Building it would ERASE these disks of the host:\n")
		if err := list(&out, disks[site.Erase]); err != nil {
			return nil, err
		}
	}
	if len(disks[site.Keep]) > 0 {
		fmt.Fprint(&out, "\nIt would use these with the data that is on them:\n")
		if err := list(&out, disks[site.Keep]); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func list(out *bytes.Buffer, disks []site.MachineDisk) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, d := range disks {
		if _, err := fmt.Fprintf(w, "  %s\tfor %s\n", d.Path, d.Machine); err != nil {
			return err
		}
	}
	return w.Flush()
}
