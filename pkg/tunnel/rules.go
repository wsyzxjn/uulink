package tunnel

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

// CLIMapping holds the command-line mapping flags that accompany configured
// mappings. Every field is optional.
type CLIMapping struct {
	RuleID     string // -rule-id
	Mapping    string // -mapping LOCAL:REMOTE (single ports or ranges)
	LocalHost  string // -local-host
	LocalPort  string // -local (port or range)
	RemoteHost string // -remote-host
	RemotePort string // -remote-port (port or range)
}

// BuildRules expands configured mappings followed by the command-line
// mapping flags into listener rules. A rule without an ID gets a random
// numeric one; ranges always get generated IDs so every port is unique.
func BuildRules(mappings []auth.PortMapping, cli CLIMapping) ([]Rule, error) {
	var rules []Rule
	seen := make(map[string]bool)

	appendRule := func(rule Rule) error {
		if rule.ID == "" {
			rule.ID = GenerateRuleID()
		}
		if _, err := strconv.ParseUint(rule.ID, 10, 64); err != nil {
			return fmt.Errorf("rule %s: rule-id must be numeric: %w", rule.ID, err)
		}
		if rule.LocalPort < 1 || rule.LocalPort > 65535 || rule.TargetPort < 1 || rule.TargetPort > 65535 {
			return fmt.Errorf("rule %s: local_port and remote_port must be between 1 and 65535", rule.ID)
		}
		if seen[rule.ID] {
			return fmt.Errorf("duplicate rule ID %s", rule.ID)
		}
		seen[rule.ID] = true
		rules = append(rules, rule)
		return nil
	}
	appendPairs := func(pairs []PortPair, ruleID, localHost, remoteHost, protocol string, slot int) error {
		switch protocol {
		case "", "tcp":
			protocol = "tcp"
		case "udp":
		default:
			return fmt.Errorf("unknown mapping protocol %q (want tcp or udp)", protocol)
		}
		if slot < 0 || slot > settings.HardSessionLimit {
			return fmt.Errorf("session_slot must be between 0 and %d", settings.HardSessionLimit)
		}
		if localHost == "" {
			localHost = "127.0.0.1"
		}
		if remoteHost == "" {
			remoteHost = "127.0.0.1"
		}
		for _, pair := range pairs {
			id := ruleID
			if len(pairs) > 1 {
				id = "" // generate unique numeric rule IDs across ranges
			}
			if err := appendRule(Rule{
				ID:          id,
				Protocol:    protocol,
				SessionSlot: slot,
				LocalHost:   localHost,
				LocalPort:   pair.LocalPort,
				TargetHost:  remoteHost,
				TargetPort:  pair.RemotePort,
			}); err != nil {
				return err
			}
		}
		return nil
	}

	for _, mapping := range mappings {
		var pairs []PortPair
		var err error
		switch {
		case mapping.Range != "":
			pairs, err = ParsePortMappingSpec(mapping.Range)
		case mapping.LocalRange != "" || mapping.RemoteRange != "":
			localSpec := mapping.LocalRange
			if localSpec == "" && mapping.LocalPort != 0 {
				localSpec = strconv.Itoa(mapping.LocalPort)
			}
			remoteSpec := mapping.RemoteRange
			if remoteSpec == "" && mapping.RemotePort != 0 {
				remoteSpec = strconv.Itoa(mapping.RemotePort)
			}
			pairs, err = ExpandPortRange(localSpec, remoteSpec)
		case mapping.LocalPort != 0 && mapping.RemotePort != 0:
			pairs = []PortPair{{LocalPort: mapping.LocalPort, RemotePort: mapping.RemotePort}}
		default:
			return nil, fmt.Errorf("mapping must specify local and remote ports or ranges")
		}
		if err != nil {
			return nil, fmt.Errorf("mapping rule: %w", err)
		}
		if err := appendPairs(pairs, mapping.RuleID, mapping.LocalHost, mapping.RemoteHost, mapping.Protocol, mapping.SessionSlot); err != nil {
			return nil, err
		}
	}

	if cli.Mapping != "" {
		protocol, spec, prefixed := strings.Cut(cli.Mapping, "/")
		if !prefixed {
			protocol, spec = "tcp", cli.Mapping
		}
		pairs, err := ParsePortMappingSpec(spec)
		if err != nil {
			return nil, fmt.Errorf("-mapping: %w", err)
		}
		if err := appendPairs(pairs, cli.RuleID, cli.LocalHost, cli.RemoteHost, protocol, 0); err != nil {
			return nil, err
		}
	}

	if cli.LocalPort != "" || cli.RemotePort != "" {
		if cli.LocalPort == "" || cli.RemotePort == "" {
			return nil, fmt.Errorf("both -local and -remote-port are required for a command-line mapping")
		}
		if len(mappings) > 0 && cli.RuleID != "" {
			return nil, fmt.Errorf("-rule-id cannot be applied globally when config mappings define their own rule_id")
		}
		pairs, err := ExpandPortRange(cli.LocalPort, cli.RemotePort)
		if err != nil {
			return nil, fmt.Errorf("cli port mapping: %w", err)
		}
		if err := appendPairs(pairs, cli.RuleID, cli.LocalHost, cli.RemoteHost, "tcp", 0); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

// ValidateSessionSlots checks the resolved local limit before joining a room.
func ValidateSessionSlots(rules []Rule, limit int) error {
	for _, rule := range rules {
		if rule.SessionSlot < 0 || rule.SessionSlot > limit {
			return fmt.Errorf("rule %s: session_slot must be between 0 and network.session_limit (%d)", rule.ID, limit)
		}
	}
	return nil
}
