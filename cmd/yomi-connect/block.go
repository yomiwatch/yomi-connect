package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

// commandTimeout bounds an operator command (database and DNS provider).
const commandTimeout = time.Minute

// runCommand runs an operator subcommand on the Connect host, with the
// service's configuration (same database and DNS provider):
//
//	yomi-connect block <id> [reason...]   kill switch for abuse
//	yomi-connect unblock <id>
func runCommand(args []string, stdout io.Writer, getenv func(string) string, log *slog.Logger) error {
	name := args[0]
	switch {
	case name != "block" && name != "unblock":
		return fmt.Errorf("unknown command %q (commands: block <id> [reason], unblock <id>)", name)
	case len(args) < 2 || name == "unblock" && len(args) != 2:
		if name == "block" {
			return errors.New("usage: yomi-connect block <id> [reason]")
		}
		return errors.New("usage: yomi-connect unblock <id>")
	}
	id := strings.ToLower(strings.TrimSpace(args[1]))
	if !ids.ValidServerID(id) {
		return fmt.Errorf("%q is not a server id (the first label of <id>.s.yomi.watch)", args[1])
	}
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	svc := api.New(api.Config{Zone: cfg.Zone, Version: version, Logger: log}, st, newProvider(cfg, log), pairing.New(time.Now))
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if name == "block" {
		err = svc.Block(ctx, id, strings.Join(args[2:], " "))
	} else {
		err = svc.Unblock(ctx, id)
	}
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no server with id %s", id)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w (run the command again)", name, id, err)
	}
	_, err = fmt.Fprintf(stdout, "%s %sed\n", id, name)
	return err
}
