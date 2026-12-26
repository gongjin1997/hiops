package transport_test

import (
	"os"
	"path/filepath"
	"testing"

	"hiops/internal/agent/transport"
)

func TestFindProgramSupportsSystemsWithSeparateBin(t *testing.T) {
	usrBin, bin := t.TempDir(), t.TempDir()
	write := func(dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(bin, "systemctl")
	if got, want := transport.FindProgram("systemctl", usrBin, bin), filepath.Join(bin, "systemctl"); got != want {
		t.Fatalf("只在 /bin 时应取 /bin：got %s want %s", got, want)
	}
	write(usrBin, "systemctl")
	if got, want := transport.FindProgram("systemctl", usrBin, bin), filepath.Join(usrBin, "systemctl"); got != want {
		t.Fatalf("两处都有时应取 /usr/bin：got %s want %s", got, want)
	}
	if got, want := transport.FindProgram("loginctl", usrBin, bin), filepath.Join(usrBin, "loginctl"); got != want {
		t.Fatalf("都没有时应给出首选路径：got %s want %s", got, want)
	}
	if err := os.Mkdir(filepath.Join(usrBin, "uname"), 0700); err != nil {
		t.Fatal(err)
	}
	write(bin, "uname")
	if got, want := transport.FindProgram("uname", usrBin, bin), filepath.Join(bin, "uname"); got != want {
		t.Fatalf("同名目录不能当程序：got %s want %s", got, want)
	}
}
