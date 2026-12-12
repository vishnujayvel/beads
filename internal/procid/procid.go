// Package procid provides process-birth identity for safe reattachment and
// signaling of managed child processes. Its Token and Verify shape
// intentionally matches the API requested in gastownhall/beads#4513 for
// internal/doltserver, so that package can adopt it later. On macOS, where
// this package has no pidfd equivalent, signaling uses verify, signal, verify
// and retains a residual PID-reuse race.
package procid

import "strings"

// Token is an opaque, versioned process-birth identity.
type Token string

// ForeignPlatform returns the operating system tok was captured on when that
// is not the one this build captures tokens on, and "" otherwise. Tokens are
// only comparable on the platform that captured them, so a foreign token
// names a process this host cannot verify or signal (for example a Windows
// bd's proxy recorded on a drive that WSL also mounts). The comparison is
// with the capturing platform rather than GOOS: an android build captures
// linux tokens. Tokens outside the "<os>-v<N>:" form, tokens from an
// operating system this package does not capture on, and every token on a
// platform with no capture support report "".
func ForeignPlatform(tok Token) string {
	return foreignPlatformOn(tok, capturePlatform)
}

func foreignPlatformOn(tok Token, own string) string {
	if own == "" {
		return ""
	}
	prefix, _, ok := strings.Cut(string(tok), ":")
	if !ok {
		return ""
	}
	platform, version, ok := strings.Cut(prefix, "-v")
	if !ok || version == "" || strings.Trim(version, "0123456789") != "" {
		return ""
	}
	switch platform {
	case "linux", "windows", "darwin":
	default:
		return ""
	}
	if platform == own {
		return ""
	}
	return platform
}

// PlatformDisplayName renders a platform name ForeignPlatform returns, or a
// GOOS value, for user-facing messages.
func PlatformDisplayName(platform string) string {
	switch platform {
	case "linux", "android":
		return "Linux (including WSL)"
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	default:
		return platform
	}
}
