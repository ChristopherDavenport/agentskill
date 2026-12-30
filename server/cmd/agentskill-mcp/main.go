// Command agentskill-mcp serves directories of Agent Skills over MCP on
// stdio, to a host of the skills extension, io.modelcontextprotocol/skills.
//
//	agentskill-mcp -dir ~/.claude/skills -dir /srv/skills -manage ~/.learned
//
// Each -dir is a directory whose direct children are skills; of two of one name
// the first is served. -manage is one more, apart from those, in which any
// client may write skills with the tool skill_manage: whether its model's call
// may run is the host's to decide. A skill that cannot be served, too large say,
// is named on standard error, with why.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/ChristopherDavenport/agentskill"
	"github.com/ChristopherDavenport/agentskill/server"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], &sdk.StdioTransport{}, os.Stderr); err != nil && !errors.Is(err, context.Canceled) {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "agentskill-mcp:", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, t sdk.Transport, stderr io.Writer) error {
	o := server.Options{LeftOut: func(err error) { fmt.Fprintln(stderr, "agentskill-mcp:", err) }}
	flags := flag.NewFlagSet("agentskill-mcp", flag.ContinueOnError)
	flags.Func("dir", "a directory of skills to serve; may be repeated", func(dir string) error {
		src, err := agentskill.Dir(dir)
		o.Sources = append(o.Sources, src)
		return err
	})
	flags.StringVar(&o.Manage, "manage", "", "a directory of skills to serve, and in which skill_manage writes them")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if len(o.Sources) == 0 && o.Manage == "" || flags.NArg() > 0 {
		return errors.New("agentskill-mcp takes one or more of -dir <directory> and -manage <directory>, and no other argument")
	}
	s, err := server.New("agentskill", version(), o)
	if err != nil {
		return err
	}
	return s.Run(ctx, t)
}

// version is the module version the command was built at, "(devel)" for a build
// from a working tree.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}
