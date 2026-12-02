//go:build !experiments

package main

import (
	"flag"

	"github.com/wsyzxjn/uulink/pkg/peer"
)

// The protocol experiments are compiled in with -tags experiments; without
// the tag their flags are not registered, so these are never reached.

func bindExperimentFlags(*flag.FlagSet) {}

func addFrameInspector(*command) {}

func startMixKCPProbe(*peer.Peer) {}

func validateExperimentFlags() error { return nil }
