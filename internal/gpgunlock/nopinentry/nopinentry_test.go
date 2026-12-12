package nopinentry

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReached(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	lines := "start args=[] DISPLAY=[] WAYLAND_DISPLAY=[] DBUS_SESSION_BUS_ADDRESS=[]\n" +
		"start args=[--display :0] DISPLAY=[:0] WAYLAND_DISPLAY=[] DBUS_SESSION_BUS_ADDRESS=[]\n" +
		"start args=[] DISPLAY=[] WAYLAND_DISPLAY=[] DBUS_SESSION_BUS_ADDRESS=[unix:path=/run/user/1000/bus]\n" +
		"prompt GETPIN\n"
	if err := os.WriteFile(log, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"start args=[--display :0] DISPLAY=[:0] WAYLAND_DISPLAY=[] DBUS_SESSION_BUS_ADDRESS=[]",
		"start args=[] DISPLAY=[] WAYLAND_DISPLAY=[] DBUS_SESSION_BUS_ADDRESS=[unix:path=/run/user/1000/bus]",
		"prompt GETPIN",
	}
	if got := Reached(log); !reflect.DeepEqual(got, want) {
		t.Fatalf("Reached = %q, want %q", got, want)
	}
	if got := Reached(filepath.Join(t.TempDir(), "none")); got != nil {
		t.Fatalf("no log: %q", got)
	}
}

func TestEnv(t *testing.T) {
	got := Env([]string{"PATH=/bin", "DISPLAY=:0", "WAYLAND_DISPLAY=wayland-1", "DBUS_SESSION_BUS_ADDRESS=x", "DISPLAYX=y"})
	if want := []string{"PATH=/bin", "DISPLAYX=y"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Env = %q, want %q", got, want)
	}
}
