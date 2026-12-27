package main

import (
	"context"
	"flag"

	"github.com/wsyzxjn/uulink/pkg/api"
)

// serve exposes this account's device: it registers the device as controllable,
// creates a room, and answers controllers that run `uulink connect -device`.

type serveOptions struct {
	official bool
	mapping  mappingFlags
	policy   policyFlags
	sessions sessionFlags
	roomFile string
}

func serveCommand() *command {
	opts := &serveOptions{}
	return &command{
		name:    "serve",
		summary: "Expose this device to controllers of the same account",
		long: `Requires a logged-in config (see 'uulink login'). Mapping flags declare
listeners on this side that reach services on the controller; without them the
process only accepts the controller's inbound mappings, subject to the security
policy flags.`,
		bind: func(fs *flag.FlagSet) {
			fs.BoolVar(&opts.official, "official", false, "accept the UU Remote client's TCP port-mapping channels")
			opts.mapping.bind(fs)
			opts.policy.bind(fs)
			opts.sessions.bind(fs)
			fs.StringVar(&opts.roomFile, "room-file", "", debugUsagePrefix+"write the room connection info to this file for a same-host controller")
		},
		run: func(g *globalOptions) error {
			cfg, err := loadConfig(g, false)
			if err != nil {
				return err
			}
			rules, err := opts.mapping.rules(cfg)
			if err != nil {
				return err
			}
			policy, err := opts.policy.policy(cfg)
			if err != nil {
				return err
			}
			sessions, err := opts.sessions.resolve(cfg)
			if err != nil {
				return err
			}
			if opts.official {
				sessions, err = sessions.forOfficialPeer(rules)
				if err != nil {
					return err
				}
			}
			client := api.NewClient(cfg)
			hostname, _ := cfg.EffectiveHostname()
			meta := managedTunnel{
				Official:  opts.official,
				Kind:      "serve",
				Label:     "同账号隧道 · " + hostname,
				DeviceID:  cfg.DeviceID,
				Transport: "auto",
				Sessions:  sessions.target,
				Rules:     rules,
				AllowLAN:  policy.AllowLAN,
			}
			return runWithControlAPI(g, cfg, meta, func(ctx context.Context, onEvent func(string, error), _ func(string, string)) error {
				return recoverTunnelContext(ctx, onEvent, func(runCtx context.Context, ready func()) error {
					return doServe(runCtx, client, cfg, rules, g.configPath, opts.roomFile, policy, sessions.target, opts.official, ready)
				})
			})
		},
	}
}
