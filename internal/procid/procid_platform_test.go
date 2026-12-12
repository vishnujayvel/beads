package procid

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestForeignPlatformOn(t *testing.T) {
	cases := []struct {
		tok  Token
		goos string
		want string
	}{
		{"windows-v1:133", "linux", "windows"},
		{"linux-v1:boot:42", "windows", "linux"},
		{"darwin-v1:1.2", "linux", "darwin"},
		{"linux-v2:boot:42", "darwin", "linux"},
		{"linux-v1:boot:42", "linux", ""},
		{"windows-v1:133", "windows", ""},
		{"darwin-v1:1.2", "darwin", ""},
		{"", "linux", ""},
		{"birth", "linux", ""},
		{"windows-v1", "linux", ""},
		{"windows:133", "linux", ""},
		{"windows-v:133", "linux", ""},
		{"windows-vx:133", "linux", ""},
		{"freebsd-v1:7", "linux", ""},
		{"windows-v1:133", "", ""},
		{"linux-v1:boot:42", "", ""},
	}
	for _, tc := range cases {
		if got := foreignPlatformOn(tc.tok, tc.goos); got != tc.want {
			t.Errorf("foreignPlatformOn(%q, %q) = %q, want %q", tc.tok, tc.goos, got, tc.want)
		}
	}
}

func TestForeignPlatformOwnCaptureIsNotForeign(t *testing.T) {
	if capturePlatform == "" {
		t.Skip("procid captures no tokens on " + runtime.GOOS)
	}
	tok, err := Capture(os.Getpid())
	if err != nil {
		t.Fatalf("Capture(self): %v", err)
	}
	if platform, _, _ := strings.Cut(string(tok), "-v"); platform != capturePlatform {
		t.Fatalf("own token %q does not start with capturePlatform %q", tok, capturePlatform)
	}
	if got := ForeignPlatform(tok); got != "" {
		t.Fatalf("ForeignPlatform(own token %q) = %q, want \"\"", tok, got)
	}
}
