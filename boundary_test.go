package backend

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the Go compiler's nested internal rule without adding domain modules.
func TestPrivateAdapter(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module medcation.care/backend\n\ngo 1.27.5\n")
	write("internal/modules/owner/internal/adapter/store.go", "package adapter")
	for _, consumer := range []string{"owner", "other"} {
		path := "internal/modules/" + consumer
		write(path+"/use.go", "package "+consumer+"\nimport _ \"medcation.care/backend/internal/modules/owner/internal/adapter\"")
		cmd := exec.Command("go", "build", "./"+path)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if consumer == "owner" && err != nil {
			t.Fatal(err, string(out))
		}
		if consumer == "other" && (err == nil || !strings.Contains(string(out), "use of internal package medcation.care/backend/internal/modules/owner/internal/adapter not allowed")) {
			t.Fatal("expected private import rejection", err, string(out))
		}
	}
}
