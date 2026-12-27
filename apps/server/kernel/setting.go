// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"

	"github.com/pulseward/pulseward/apps/server/internal/config"
)

// Setting is a number or switch of the whole instance: its environment variable when that is set
// (Locked), else what an instance admin saved (core/auth, table auth.settings), else Default.
// It changes at runtime, so call Get or On every time instead of keeping the value.
type Setting struct {
	Key      string // "<module ID>.<name>", persisted: never rename
	Label    string
	Env      string
	Switch   bool // Default, Min and Max are then 0 or 1
	Default  int
	Min, Max int // bound what an admin can save; the variable only has Min
	Locked   bool
	value    atomic.Int64
}

// Configurable is implemented by modules with settings an instance admin may change.
type Configurable interface {
	Settings() []*Setting
}

// NewSetting is a number, read from env until something is saved.
func NewSetting(key, label, env string, def, min, max int) *Setting {
	_, err := strconv.Atoi(os.Getenv(env))
	s := &Setting{Key: key, Label: label, Env: env, Default: def, Min: min, Max: max, Locked: err == nil}
	s.value.Store(int64(config.Int(env, def, min)))
	return s
}

// NewSwitch is a switch that is on by default.
func NewSwitch(key, label, env string) *Setting {
	_, err := strconv.ParseBool(os.Getenv(env))
	s := &Setting{Key: key, Label: label, Env: env, Switch: true, Default: 1, Max: 1, Locked: err == nil}
	if config.On(env) {
		s.value.Store(1)
	}
	return s
}

func (s *Setting) Get() int { return int(s.value.Load()) }
func (s *Setting) On() bool { return s.Get() != 0 }

// Set applies a saved value; without effect when the variable is set.
func (s *Setting) Set(v int) {
	if !s.Locked {
		s.value.Store(int64(min(max(v, s.Min), s.Max)))
	}
}

// Parse reads a value from JSON: true or false for a switch, else a whole number from Min to Max.
func (s *Setting) Parse(raw json.RawMessage) (int, error) {
	if s.Switch {
		var on *bool
		if json.Unmarshal(raw, &on) != nil || on == nil {
			return 0, fmt.Errorf("must be true or false")
		}
		if *on {
			return 1, nil
		}
		return 0, nil
	}
	var n *int
	if json.Unmarshal(raw, &n) != nil || n == nil || *n < s.Min || *n > s.Max {
		return 0, fmt.Errorf("must be a whole number from %d to %d (empty = %d)", s.Min, s.Max, s.Default)
	}
	return *n, nil
}

// JSON is v as Parse reads it.
func (s *Setting) JSON(v int) any {
	if s.Switch {
		return v != 0
	}
	return v
}
