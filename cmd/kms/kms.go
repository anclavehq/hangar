package kms

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/sse"
)

// Command returns `hangar kms`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "kms", Short: "Manage the KMS keys behind SSE-S3 and SSE-KMS"},
		cmdutil.Group(&cobra.Command{Use: "key", Short: "Create, rotate, enable and disable KMS keys"}, keyCommands(rt)...),
		rewrapCommand(rt),
	)
}

func keyCommands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		listCommand(rt),
		createCommand(rt),
		keyActionCommand(rt, keyGet, "get"),
		keyActionCommand(rt, keyRotate, "rotate"),
		keyActionCommand(rt, keyEnable, "enable"),
		keyActionCommand(rt, keyDisable, "disable"),
	}
}

func createCommand(rt *cmdutil.Runtime) *cobra.Command {
	var description string

	cmd := &cobra.Command{
		Use:   "create [key-id]",
		Short: "Create a KMS key; without an id the server picks one",
		Args:  cmdutil.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := client.CreateKMSKeyRequest{Description: description}
			if len(args) == 1 {
				req.ID = args[0]
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			key, err := c.CreateKMSKey(req)
			if err != nil {
				return fmt.Errorf("create KMS key: %w", err)
			}
			return printKey(rt, key)
		},
	}
	cmd.Flags().StringVar(&description, "description", "", "free-form description of the key")
	return cmd
}

func listCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List KMS keys",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			keys, err := c.ListKMSKeys()
			if err != nil {
				return fmt.Errorf("list KMS keys: %w", err)
			}

			rows := make([][]string, 0, len(keys))
			for _, k := range keys {
				rows = append(rows, []string{k.ID, cmdutil.YesNo(k.Enabled), strconv.FormatInt(k.LatestVersion, 10), cmdutil.Timestamp(k.CreatedAt), k.Description})
			}
			return rt.PrintList(keys, []string{"id", "enabled", "version", "created", "description"}, rows, "No KMS keys.")
		},
	}
}

type keyAction struct {
	short   string
	failure string
	confirm string
	call    func(*client.Client, string) (*sse.KMSKey, error)
}

var (
	keyGet = keyAction{
		short:   "Show a KMS key with its status and latest version",
		failure: "get",
		call:    (*client.Client).GetKMSKey,
	}
	keyRotate = keyAction{
		short:   "Add a version to a KMS key: new objects use it, existing objects stay readable",
		failure: "rotate",
		call:    (*client.Client).RotateKMSKey,
	}
	keyEnable = keyAction{
		short:   "Enable a KMS key",
		failure: "enable",
		call:    (*client.Client).EnableKMSKey,
	}
	keyDisable = keyAction{
		short:   "Disable a KMS key: objects encrypted with it can no longer be read or written",
		failure: "disable",
		confirm: "Disable KMS key %q? Objects encrypted with it become unreadable until it is enabled again.",
		call:    (*client.Client).DisableKMSKey,
	}
)

func keyActionCommand(rt *cmdutil.Runtime, action keyAction, verb string) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <key-id>",
		Short: action.short,
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if action.confirm != "" {
				if err := rt.Confirm(fmt.Sprintf(action.confirm, args[0])); err != nil {
					return err
				}
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			key, err := action.call(c, args[0])
			if err != nil {
				return fmt.Errorf("%s KMS key %s: %w", action.failure, args[0], err)
			}
			return printKey(rt, key)
		},
	}
}

func printKey(rt *cmdutil.Runtime, k *sse.KMSKey) error {
	return rt.PrintFields(k,
		cmdutil.Field{Name: "Id", Value: k.ID},
		cmdutil.Field{Name: "Enabled", Value: cmdutil.YesNo(k.Enabled)},
		cmdutil.Field{Name: "Latest version", Value: strconv.FormatInt(k.LatestVersion, 10)},
		cmdutil.Field{Name: "Created", Value: cmdutil.Timestamp(k.CreatedAt)},
		cmdutil.Field{Name: "Description", Value: k.Description},
	)
}

func rewrapCommand(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "rewrap", Short: "Re-seal stored data keys under the latest key versions"},
		rewrapStartCommand(rt),
		rewrapStatusCommand(rt),
	)
}

func rewrapStartCommand(rt *cmdutil.Runtime) *cobra.Command {
	var bucketName string

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start re-sealing data keys without re-encrypting data; resumes an interrupted run",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			status, err := c.StartKMSRewrap(client.StartKMSRewrapRequest{Bucket: bucketName})
			if err != nil {
				return fmt.Errorf("start KMS rewrap: %w", err)
			}
			return rt.PrintObject(status)
		},
	}
	cmd.Flags().StringVar(&bucketName, "bucket", "", "only rewrap the objects of this bucket")
	return cmd
}

func rewrapStatusCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the progress of the rewrap job",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			status, err := c.GetKMSRewrap()
			if err != nil {
				return fmt.Errorf("get KMS rewrap status: %w", err)
			}
			return rt.PrintObject(status)
		},
	}
}
