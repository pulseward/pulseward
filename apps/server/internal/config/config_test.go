package config

import "testing"

func TestInt(t *testing.T) {
	const key = "PULSEWARD_CONFIG_TEST_INT"
	for v, want := range map[string]int{"": 7, "x": 7, "0": 1, "-3": 1, "12": 12} {
		t.Setenv(key, v)
		if got := Int(key, 7, 1); got != want {
			t.Errorf("%q: %d, want %d", v, got, want)
		}
	}
	t.Setenv(key, "0")
	if got := Int(key, 7, 0); got != 0 {
		t.Errorf("min 0: %d", got)
	}
}
