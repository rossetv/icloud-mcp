package heic

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A test binary is in no app bundle, so it has no helper to start.
func TestWithoutItsHelperNothingIsConverted(t *testing.T) {
	UseHelper(true)
	defer UseHelper(false)
	if out, err := ToJPEG(context.Background(), fixture(t), 0, 0); !errors.Is(err, errNoHelper) || out != nil {
		t.Errorf("%d bytes, %v", len(out), err)
	}
	if err := CheckHelper(context.Background()); !errors.Is(err, errNoHelper) {
		t.Errorf("check: %v", err)
	}
}

const bundled = "HEIC_TEST_BUNDLE"

// TestHelperInABundle runs a copy of this test binary as the app of a bundle
// that holds the helper, signed as a release is, so that launchd starts it.
func TestHelperInABundle(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "Test.app", "Contents")
	service := filepath.Join(app, "XPCServices", "test.icloud-mcp-heic.photo.xpc", "Contents")
	for _, d := range []string{filepath.Join(app, "MacOS"), filepath.Join(service, "MacOS")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(app, "MacOS", "test")
	command("cp", self, exe)
	command("plutil", "-create", "xml1", filepath.Join(app, "Info.plist"))
	command("plutil", "-insert", "CFBundleIdentifier", "-string", "test.icloud-mcp-heic", filepath.Join(app, "Info.plist"))
	command("plutil", "-insert", "CFBundleExecutable", "-string", "test", filepath.Join(app, "Info.plist"))
	command("cp", "../../../packaging/photo-helper/Info.plist", filepath.Join(service, "Info.plist"))
	command("plutil", "-replace", "CFBundleIdentifier", "-string", "test.icloud-mcp-heic.photo", filepath.Join(service, "Info.plist"))

	bridge := filepath.Join(dir, "bridge.o")
	command("clang", "-fobjc-arc", "-Dheic_decode=real_heic_decode", "-c", "bridge.m", "-o", bridge)
	main, faulty := filepath.Join(dir, "main.o"), filepath.Join(dir, "faulty.o")
	command("clang", "-fobjc-arc", "-I.", "-DHEIC_HELPER_SECONDS=2", "-DHEIC_HELPER_IDLE=6", "-D_exit=slow_exit",
		"-c", "../../../helper/photo/main.m", "-o", main)
	command("clang", "-fobjc-arc", "-I.", "-c", "testdata/faulty_helper.m", "-o", faulty)
	command("clang", "-framework", "Foundation", "-framework", "CoreGraphics", "-framework", "ImageIO",
		main, faulty, bridge, "-o", filepath.Join(service, "MacOS", "photo-helper"))
	command("codesign", "--force", "--sign", "-", "--options", "runtime",
		"--entitlements", "../../../packaging/photo-helper/photo.entitlements", filepath.Dir(service))
	command("codesign", "--force", "--sign", "-", filepath.Dir(app))

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestInsideTheBundle$", "-test.v")
	cmd.Env = append(os.Environ(), bundled+"="+filepath.Join(service, "MacOS", "photo-helper"))
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: TestInsideTheBundle")) {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestInsideTheBundle is the part of TestHelperInABundle that runs in the bundle.
func TestInsideTheBundle(t *testing.T) {
	helper := os.Getenv(bundled)
	if helper == "" {
		t.Skip("run by TestHelperInABundle")
	}
	running := func() bool { return exec.Command("pgrep", "-f", helper).Run() == nil }
	gone := func(after string, within time.Duration) {
		t.Helper()
		for end := time.Now().Add(within); running(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: the helper is still running", after)
			}
		}
	}
	data := fixture(t)
	here := map[int]string{}
	for _, maxBytes := range []int{0, 900} {
		out, err := ToJPEG(context.Background(), data, 0, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		here[maxBytes] = string(out)
	}
	jpg := sideways(t)
	smaller, err := run(context.Background(), jpg, 32, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	UseHelper(true)
	same := func(name string, maxBytes int) {
		t.Helper()
		out, err := ToJPEG(context.Background(), data, 0, maxBytes)
		if err != nil || string(out) != here[maxBytes] {
			t.Fatalf("%s: %d bytes, %v; want the %d made in this process", name, len(out), err, len(here[maxBytes]))
		}
	}
	if err := CheckHelper(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !running() {
		t.Fatal("the check did not go through the helper")
	}
	same("whole", 0)
	same("made smaller", 900)
	if out, err := ToJPEG(context.Background(), jpg, 32, 0); err != nil || !bytes.Equal(out, smaller) {
		t.Fatalf("a JPEG: %d bytes, %v; want the %d made in this process", len(out), err, len(smaller))
	}

	huge := bytes.Clone(data)
	for i := 0; i+16 <= len(huge); i++ {
		if string(huge[i:i+4]) == "ispe" {
			binary.BigEndian.PutUint32(huge[i+8:], 20000)
			binary.BigEndian.PutUint32(huge[i+12:], 20000)
		}
	}
	if _, err := ToJPEG(context.Background(), huge, 0, 0); !errors.Is(err, errPixels) {
		t.Fatalf("too many pixels: %v", err)
	}

	// More photos than one helper takes, none of them lost to its ending.
	pid := func() string {
		out, _ := exec.Command("pgrep", "-f", helper).Output()
		return string(out)
	}
	first := pid()
	for range 25 {
		same("in a row", 0)
	}
	if pid() == first {
		t.Fatal("one helper took them all")
	}

	if out, err := ToJPEG(context.Background(), data, 1, 0); !errors.Is(err, errStopped) || out != nil {
		t.Fatalf("a crash: %d bytes, %v", len(out), err)
	}
	same("after a crash", 0)

	old := helperTime
	helperTime = time.Second
	if out, err := ToJPEG(context.Background(), data, 2, 0); !errors.Is(err, errSlow) || out != nil {
		t.Fatalf("too slow: %d bytes, %v", len(out), err)
	}
	helperTime = old
	// Sent while the helper is still held up, so it ends under this one.
	same("straight after one that took too long", 0)

	helperTime = time.Second
	if _, err := ToJPEG(context.Background(), data, 2, 0); !errors.Is(err, errSlow) {
		t.Fatalf("too slow again: %v", err)
	}
	helperTime = old
	// Sooner than the idle time would end it.
	gone("a photo that took too long", 3*time.Second)

	same("after that", 0)
	gone("left idle", 10*time.Second)
}
