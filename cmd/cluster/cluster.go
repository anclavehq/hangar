package cluster

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
)

// Command returns `hangar cluster`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "cluster", Short: "Set up, inspect and manage a cluster (beta)"},
		initCommand(rt),
		callCommand(rt, "status", "Show cluster members, layout version and health", (*client.Client).GetClusterStatus),
		cmdutil.Group(&cobra.Command{Use: "node", Short: "Drain or remove a node"},
			nodeCommand(rt, "drain", "Mark a node as draining: new writes skip it, reads still use it", "", (*client.Client).DrainClusterNode),
			nodeCommand(rt, "remove", "Remove a node from the layout", "Remove node %q from the cluster layout?", (*client.Client).RemoveClusterNode),
		),
		cmdutil.Group(&cobra.Command{Use: "layout", Short: "Inspect and apply the cluster layout"},
			callCommand(rt, "get", "Show the applied layout", (*client.Client).GetClusterLayout),
			layoutApplyCommand(rt),
			cmdutil.Deprecate(rt, callCommand(rt, "show", "Show the applied layout", (*client.Client).GetClusterLayout), "hangar cluster layout get"),
		),
		cmdutil.Group(&cobra.Command{Use: "anti-entropy", Short: "Repair diverging replicas"},
			callCommand(rt, "run", "Run an anti-entropy scan and repair pass and wait for it", (*client.Client).RunClusterAntiEntropy),
		),
		cmdutil.Group(&cobra.Command{Use: "deep-scrub", Short: "Verify erasure-coded data"},
			callCommand(rt, "run", "Run a deep-scrub verification pass and wait for it", (*client.Client).RunClusterDeepScrub),
		),
		cmdutil.Group(&cobra.Command{Use: "secret", Short: "Inspect the cluster shared secret"},
			callCommand(rt, "status", "Show the fingerprints of the current and previous shared secrets", (*client.Client).GetClusterSecretStatus),
		),
	)
}

func callCommand(rt *cmdutil.Runtime, use, short string, call func(*client.Client) (map[string]any, error)) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := call(c)
			if err != nil {
				return fmt.Errorf("%s: %w", strings.TrimPrefix(cmd.CommandPath(), "hangar "), err)
			}
			return rt.PrintObject(out)
		},
	}
}

func nodeCommand(rt *cmdutil.Runtime, verb, short, confirm string, call func(*client.Client, string) (map[string]any, error)) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <node-id>",
		Short: short,
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if confirm != "" {
				if err := rt.Confirm(fmt.Sprintf(confirm, args[0])); err != nil {
					return err
				}
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := call(c, args[0])
			if err != nil {
				return fmt.Errorf("%s node %s: %w", verb, args[0], err)
			}
			return rt.PrintObject(out)
		},
	}
}

func layoutApplyCommand(rt *cmdutil.Runtime) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply a layout from a JSON document; its version must be above the current one",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := cmdutil.ReadDocument(rt, file)
			if err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.ApplyClusterLayout(raw)
			if err != nil {
				return fmt.Errorf("apply cluster layout: %w", err)
			}
			return rt.PrintObject(out)
		},
	}
	cmdutil.FileFlag(cmd, &file, "layout")
	return cmd
}

type initOptions struct {
	bindAddr string
	seeds    []string
	nodeID   string
	zone     string
	capacity int64
	out      string
}

func initCommand(rt *cmdutil.Runtime) *cobra.Command {
	var opts initOptions

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Generate a shared secret and print a [cluster] configuration block (TOML)",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			block, err := clusterBlock(opts)
			if err != nil {
				return err
			}

			if opts.out == "" {
				_, err := fmt.Fprint(rt.Out, block)
				return err
			}

			if err := os.WriteFile(opts.out, []byte(block), 0o600); err != nil {
				return fmt.Errorf("write %s: %w", opts.out, err)
			}
			rt.Notice("Wrote %s (mode 0600).", opts.out)
			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&opts.bindAddr, "bind-addr", ":7000", "cluster RPC address, also advertised to peers")
	flags.StringVar(&opts.bindAddr, "listen", ":7000", "deprecated alias of --bind-addr")
	_ = flags.MarkHidden("listen") // defined above, marking cannot fail
	flags.StringSliceVar(&opts.seeds, "seed", nil, "seed host:port; repeat for several, omit on the bootstrap node")
	flags.StringVar(&opts.nodeID, "node-id", "", "node id (default: the hostname)")
	flags.StringVar(&opts.zone, "zone", "", "zone label")
	flags.Int64Var(&opts.capacity, "capacity", 0, "capacity weight")
	flags.StringVar(&opts.out, "out", "", "write the block to this file (mode 0600) instead of stdout")
	return cmd
}

func clusterBlock(opts initOptions) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}

	var b strings.Builder
	b.WriteString("[cluster]\n")
	b.WriteString("enabled = true\n")
	fmt.Fprintf(&b, "bind_addr = %q\n", opts.bindAddr)
	fmt.Fprintf(&b, "shared_secret_b64 = %q\n", base64.StdEncoding.EncodeToString(raw[:]))

	if opts.nodeID != "" {
		fmt.Fprintf(&b, "node_id = %q\n", opts.nodeID)
	}
	if opts.zone != "" {
		fmt.Fprintf(&b, "zone = %q\n", opts.zone)
	}
	if opts.capacity > 0 {
		fmt.Fprintf(&b, "capacity = %d\n", opts.capacity)
	}
	if len(opts.seeds) > 0 {
		quoted := make([]string, len(opts.seeds))
		for i, s := range opts.seeds {
			quoted[i] = fmt.Sprintf("%q", s)
		}
		fmt.Fprintf(&b, "seeds = [%s]\n", strings.Join(quoted, ", "))
	}
	return b.String(), nil
}
