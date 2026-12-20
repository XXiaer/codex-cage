package workbench

import (
	"os/exec"
	"testing"
)

func TestBrowserFrames(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		python, err = exec.LookPath("python")
	}
	if err != nil {
		t.Skip("Python unavailable")
	}
	cmd := exec.Command(python, "-I", "browser_frames_test.py")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser display: %v\n%s", err, output)
	}
}
