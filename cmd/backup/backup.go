package backup

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	backupsvc "github.com/anclavehq/hangar/internal/service/backup"
)

// Command returns `hangar backup`; it works on the data directory, with the server stopped.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "backup", Short: "Create and restore backups of the data directory"},
		createCommand(rt),
		restoreCommand(rt),
	)
}

func createCommand(rt *cmdutil.Runtime) *cobra.Command {
	var configPath string
	var wholeCluster bool

	cmd := &cobra.Command{
		Use:   "create <dir>",
		Short: "Write a consistent backup of the database and chunks to a new directory (server stopped, or --cluster)",
		Long: "Without --cluster, back up the data directory of a stopped server.\n\n" +
			"With --cluster, ask the running node given by --server to back up every node of its cluster at the same instant: " +
			"each node writes its part to <dir>/<node id> on its own filesystem, so <dir> must be an absolute path every node can write to.",
		Args: cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if wholeCluster {
				return createClusterBackup(rt, args[0])
			}

			layout, err := loadLayout(configPath)
			if err != nil {
				return err
			}

			manifest, err := backupsvc.Create(layout, args[0])
			if err != nil {
				return fmt.Errorf("backup failed: %w", err)
			}

			if !rt.JSON() {
				rt.Notice("Backup written to %s.", args[0])
			}
			return rt.PrintObject(manifest)
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&wholeCluster, "cluster", false, "back up every node of the running cluster through the admin API")
	return cmd
}

func createClusterBackup(rt *cmdutil.Runtime, dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("a cluster backup needs an absolute directory, valid on every node: %s", dir)
	}
	c, err := rt.Client()
	if err != nil {
		return err
	}

	out, err := c.CreateClusterBackup(dir)
	if err != nil {
		return fmt.Errorf("cluster backup failed: %w", err)
	}

	if !rt.JSON() {
		rt.Notice("Cluster backup written to %s/<node id> on every node.", dir)
	}
	return rt.PrintObject(out)
}

func restoreCommand(rt *cmdutil.Runtime) *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "restore <dir>",
		Short: "Restore a backup into the configured data directory, which must be empty (server stopped)",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			layout, err := loadLayout(configPath)
			if err != nil {
				return err
			}

			target := layout.DataDir
			if len(layout.Drives) > 0 {
				target = fmt.Sprintf("%s and %d drives", layout.DataDir, len(layout.Drives))
			}
			if err := rt.Confirm(fmt.Sprintf("Restore backup %s into %s?", args[0], target)); err != nil {
				return err
			}

			manifest, err := backupsvc.Restore(args[0], layout)
			if err != nil {
				return fmt.Errorf("restore failed: %w", err)
			}

			if !rt.JSON() {
				rt.Notice("Backup %s restored into %s.", args[0], target)
			}
			return rt.PrintObject(manifest)
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	return cmd
}

func loadLayout(path string) (backupsvc.Layout, error) {
	loaded, err := config.Load(path)
	if err != nil {
		return backupsvc.Layout{}, err
	}
	if loaded.DataDirectory() == "" {
		return backupsvc.Layout{}, fmt.Errorf("data_directory is empty in %s", path)
	}

	layout := backupsvc.Layout{NodeID: loaded.ClusterNodeID(), DataDir: loaded.DataDirectory()}
	switch drives := loaded.Drives(); len(drives) {
	case 0:
	case 1:
		layout.ChunksDir = filepath.Join(drives[0], "chunks")
	default:
		layout.Drives = drives
		layout.MetadataCopies = database.CopyDirs(drives)
	}
	return layout, nil
}
