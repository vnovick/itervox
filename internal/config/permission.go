package config

import (
	"fmt"
	"strings"
)

// Permission modes (#66): the approval/sandbox flags an agent turn launches
// with. The runner-side type and the per-backend flags live in
// internal/agent/permission.go; these are the configured strings.
const (
	// PermissionModeBypass is the built-in default: approvals are bypassed.
	PermissionModeBypass = "bypass"
	// PermissionModeSandbox keeps the run non-interactive but confined.
	PermissionModeSandbox = "sandbox"
)

// validPermissionMode reports whether m names a permission mode.
func validPermissionMode(m string) bool {
	return m == PermissionModeBypass || m == PermissionModeSandbox
}

// ValidatePermissionMode rejects an unknown agent.permission_mode. Empty is
// allowed and means "the built-in default" (bypass for dispatched runs).
//
// Unlike a profile's permission_mode, which falls back with a warning, an
// unknown project-wide value is a hard error: it is the fallback a profile
// typo lands on, and falling back to bypass would run every unprofiled
// issue less confined than the operator asked for.
func ValidatePermissionMode(field, mode string) error {
	if mode == "" || validPermissionMode(mode) {
		return nil
	}
	return fmt.Errorf("config: %s must be %q or %q, got %q", field, PermissionModeBypass, PermissionModeSandbox, mode)
}

// ResolvePermissionMode returns the permission mode a profile's turns launch
// with: its own value when it names a mode, else agent.permission_mode when
// set, else bypass. An unknown profile value resolves like an empty one (the
// runner logs it; see agent.ResolvePermissionMode).
func ResolvePermissionMode(profileMode, defaultMode string) string {
	if m := strings.TrimSpace(profileMode); validPermissionMode(m) {
		return m
	}
	if m := strings.TrimSpace(defaultMode); validPermissionMode(m) {
		return m
	}
	return PermissionModeBypass
}
