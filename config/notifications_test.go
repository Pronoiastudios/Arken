package config

import "testing"

func TestDesktopNotificationsConfig(t *testing.T) {
	for _, tc := range []struct {
		setting string
		want    bool
	}{
		{"", true},
		{"desktop_notifications = true\n", true},
		{"desktop_notifications = false\n", false},
	} {
		cfg, err := Load(writeWebcapsConfig(t, tc.setting))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.DesktopNotifications(); got != tc.want {
			t.Fatalf("%q: got %t, want %t", tc.setting, got, tc.want)
		}
	}
}
