package auth

import (
	"strconv"
	"testing"
)

func TestPlatformParams(t *testing.T) {
	t.Setenv("UULINK_CLIENT_VN", "")
	t.Setenv("UULINK_CLIENT_VC", "")
	t.Setenv("UULINK_STREAMER_VERSION", "")
	tests := []struct {
		goos        string
		cfgPlatform int
		platform    string
		versionName string
		versionCode string
		streamer    string
	}{
		{"darwin", 0, "4", "4.54.0", "647", "V5.4.1"},
		{"windows", 0, "1", "4.52.1.7989", "7989", "V5.2.1.999.165780"},
		{"darwin", 1, "1", "4.52.1.7989", "7989", "V5.2.1.999.165780"},
		{"darwin", 4, "4", "4.54.0", "647", "V5.4.1"},
	}

	for _, test := range tests {
		identity := (&Config{Platform: test.cfgPlatform}).identityFor(test.goos)
		platform, versionName, versionCode := strconv.Itoa(identity.Platform), identity.VersionName, identity.VersionCode
		if platform != test.platform || versionName != test.versionName || versionCode != test.versionCode {
			t.Fatalf("platformParams(%q, %d) = (%q, %q, %q), want (%q, %q, %q)",
				test.goos, test.cfgPlatform, platform, versionName, versionCode,
				test.platform, test.versionName, test.versionCode)
		}
		if identity.StreamerVersion != test.streamer {
			t.Fatalf("streamer version for platform %s = %q, want %q", platform, identity.StreamerVersion, test.streamer)
		}
	}
}
