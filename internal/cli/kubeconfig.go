package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

func kubeconfigCommand() *cobra.Command {
	var path, from string
	cmd := &cobra.Command{
		Use:   "kubeconfig <cluster>",
		Short: "Print the file that lets kubectl into a cluster, for a day",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			for _, c := range s.InOrder() {
				if c.Name != args[0] {
					continue
				}
				keys, err := secrets.ForCluster(from, s, c.Name)
				if err != nil {
					return err
				}
				text, err := keys.Kubeconfig(s.Name+"-"+c.Name, c.API.String())
				if err != nil {
					return err
				}
				_, err = cmd.OutOrStdout().Write(text)
				return err
			}
			return fmt.Errorf("there is no cluster %s, only management, storage and platform", args[0])
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	cmd.Flags().StringVar(&from, "secrets", "", "the folder that nautikon secrets made")
	if err := cmd.MarkFlagRequired("secrets"); err != nil {
		panic(err) // a flag that is not defined above
	}
	return cmd
}
