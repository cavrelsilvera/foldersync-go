package config

import (
	"testing"
	"time"
)

func TestThemeSchedule(t *testing.T) {
	at := func(clock string) time.Time {
		t, _ := time.Parse("15:04", clock)
		return t
	}
	cases := []struct {
		light, dark, now string
		want             bool
	}{
		{"", "", "06:59", true}, // defaults 07:00 and 19:00
		{"", "", "07:00", false},
		{"", "", "18:59", false},
		{"", "", "19:00", true},
		{"08:30", "21:15", "21:14", false},
		{"08:30", "21:15", "23:59", true},
		{"20:00", "06:00", "05:59", false}, // dark period inside the day
		{"20:00", "06:00", "06:00", true},
		{"20:00", "06:00", "20:00", false},
		{"09:00", "09:00", "03:00", false}, // same time: stays light
		{"junk", "19:00", "06:00", true},   // unreadable time: its default
	}
	for _, c := range cases {
		cfg := Config{Theme: ThemeSchedule, ThemeLightFrom: c.light, ThemeDarkFrom: c.dark}
		if got := cfg.ThemeIsDark(at(c.now), false); got != c.want {
			t.Errorf("light %q dark %q at %s: dark = %v, want %v", c.light, c.dark, c.now, got, c.want)
		}
	}
	if !(Config{Theme: ThemeSystem}).ThemeIsDark(time.Now(), true) || (Config{}).ThemeIsDark(time.Now(), true) {
		t.Error("system or light theme ignored the setting")
	}
}
