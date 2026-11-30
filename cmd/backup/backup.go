package backup

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sowahq/hangar/cmd/cmdutil"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	backupsvc "github.com/sowahq/hangar/internal/service/backup"
)

// Command returns `hangar backup`; it works on the data directory, with the server stopped.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "backup", Short: "Create and restore offline backups of the data directory"},
		createCommand(rt),
		restoreCommand(rt),
	)
}

func createCommand(rt *cmdutil.Runtime) *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "create <dir>",
		Short: "Write a consistent backup of the database and chunks to a new directory (server stopped)",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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
	return cmd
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

	layout := backupsvc.Layout{DataDir: loaded.DataDirectory()}
	switch drives := loaded.Drives(); len(drives) {
	case 0:
	case 1:
		layout.ChunksDir = filepath.Join(drives[0], "chunks")
	default:
		layout.Drives = drives
		layout.MetadataCopies = database.CopyDirs(drives, loaded.MetadataCopies())
	}
	return layout, nil
}
