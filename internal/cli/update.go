package cli

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

func updateCommand() *cobra.Command {
	var path, oldPath, from, dir string
	var u repository.Update
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Bring the site's git repository to another release or site file",
		Long: `Bring the site's git repository to another release or site file.

It compares the repository with what nautikon wrote last, so it needs the old
release, and the old site file if that has changed. It stops before it would
overwrite something that was changed by hand. It never changes own/, the seeds
in clusters/ or a secret, and it commits nothing.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			if u.Site, err = site.Read(path); err != nil {
				return err
			}
			if u.OldSite, err = site.Read(cmp.Or(oldPath, path)); err != nil {
				return err
			}
			if from != "" {
				if u.Secrets, err = secrets.Read(from, u.Site.Name); err != nil {
					return err
				}
			}
			changes, err := u.Apply(cmd.Context(), dir)
			if err != nil {
				return err
			}
			text := dir + " is up to date already. Nothing was changed.\n"
			if len(changes.Written)+len(changes.Removed) > 0 {
				text = fmt.Sprintf("%s is updated: %d files written, %d removed. Nothing is committed yet.\n"+
					"Look at it with git diff. When you commit and push it, Flux changes the clusters.\n", dir, len(changes.Written), len(changes.Removed))
			}
			text += paragraph("These files were changed by hand, and they stay as they are", changes.Kept)
			text += missingFiles(changes.Missing)
			_, err = fmt.Fprint(cmd.OutOrStdout(), text)
			return err
		},
	}
	cmd.Flags().StringVar(&dir, "repository", "", "the site's git repository, without changes that are not committed")
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	cmd.Flags().StringVar(&oldPath, "old-site", "", "the site file that the repository was made from, if it has changed")
	cmd.Flags().StringVar(&u.Release, "release", "", "the folder of the new release")
	cmd.Flags().StringVar(&u.OldRelease, "old-release", "", "the folder of the release that the repository has now")
	cmd.Flags().StringVar(&from, "secrets", "", "the folder that nautikon secrets made, for secrets that the repository lacks")
	cmd.Flags().StringSliceVar(&u.Overwrite, "overwrite", nil, "a file to overwrite although it was changed by hand")
	if err := errors.Join(cmd.MarkFlagRequired("repository"), cmd.MarkFlagRequired("release"), cmd.MarkFlagRequired("old-release")); err != nil {
		panic(err) // a flag that is not defined above
	}
	return cmd
}

func missingFiles(names []string) string {
	return paragraph("These files are still missing, and what reads them can't start", names)
}

// paragraph returns a paragraph with the names, or nothing if there are none.
func paragraph(title string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "\n" + title + ":\n  " + strings.Join(names, "\n  ") + "\n"
}
