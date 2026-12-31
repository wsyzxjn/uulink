package main

import (
	"testing"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
)

func TestAcceptsConnectTypeSync(t *testing.T) {
	for _, test := range []struct {
		platform int
		version  string
		want     bool
	}{
		{auth.MacPlatform, "4.54.0", true},
		{auth.WindowsPlatform, "4.54.0", true},
		{auth.MacPlatform, "5.0.1", true},
		{auth.MacPlatform, "4.52.0", false},
		{auth.WindowsPlatform, "4.52.1", false},
		{2, "4.54.0", false},
		{auth.MacPlatform, "", false},
	} {
		if got := acceptsConnectTypeSync(api.DeviceInfo{Platform: test.platform, VersionName: test.version}); got != test.want {
			t.Errorf("platform %d version %q: got %t, want %t", test.platform, test.version, got, test.want)
		}
	}
}
