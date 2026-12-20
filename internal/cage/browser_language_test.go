package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirefoxPackageMigration(t *testing.T) {
	skipGuestScriptOnWindows(t)
	start := strings.Index(guestStart, "cage_pin_firefox\n")
	if start < 0 {
		t.Fatal("existing guests have no Firefox package migration")
	}
	end := strings.Index(guestStart[start:], "\nfi\n")
	if end < 0 {
		t.Fatal("unterminated migration")
	}
	script := "set -euo pipefail\n" + toolVersions + "\n" + guestTools + "\n" + guestStart[start:start+end+4] + "\nprintf continued\n"
	script = strings.ReplaceAll(script, "/usr/bin/firefox-esr", `"$FIXTURE/installed"`)
	script = strings.ReplaceAll(script, "/etc/apt/preferences.d", "$FIXTURE")
	script = strings.ReplaceAll(script, "/var/lib/apt/lists", `"$FIXTURE/lists"`)
	for _, mode := range []string{"installed", "older", "missing", "update-failure", "install-failure", "unavailable-failure", "newer-failure", "wrong-package-failure"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			lists := filepath.Join(dir, "lists")
			if err := os.Mkdir(lists, 0700); err != nil {
				t.Fatal(err)
			}
			for name, contents := range map[string]string{
				"security_Packages.lz4": "",
				"archive_Packages":      "package index",
				"lock":                  "",
			} {
				if err := os.WriteFile(filepath.Join(lists, name), []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			installed := map[string]string{
				"installed":     "153.8.0esr-1",
				"older":         "140.9.0esr-1",
				"newer-failure": "156.0esr-1",
			}[mode]
			if installed != "" {
				if err := os.WriteFile(filepath.Join(dir, "installed"), []byte(installed), 0755); err != nil {
					t.Fatal(err)
				}
			}
			commands := map[string]string{
				"sudo": "#!/bin/sh\nexec \"$@\"\n",
				"apt-cache": `#!/bin/sh
if [ "$MODE" = unavailable-failure ]; then echo "  Candidate: 156.0esr-1"; else echo "  Candidate: 153.9.0esr-1"; fi
`,
				"dpkg-query": `#!/bin/sh
test -f "$FIXTURE/installed" || exit 1
printf 'installed %s' "$(cat "$FIXTURE/installed")"
`,
				"apt-get": `#!/bin/sh
set -eu
[ "$DEBIAN_FRONTEND" = noninteractive ]
[ "$APT_CONFIG" = "$FIXTURE/apt.conf" ]
printf '%s\n' "$*" >> "$FIXTURE/requests"
[ "$1" = -o ]
case "$2" in DPkg::Lock::Timeout=*) ;; *) exit 92;; esac
shift 2
case "$1" in
 -o)
  [ "$#" = 5 ]
  case "$2" in
   APT::Update::Pre-Invoke::=*) sh -ec "${2#*=}";;
   *) exit 92;;
  esac
  [ ! -e "$FIXTURE/lists/security_Packages.lz4" ]
  [ -s "$FIXTURE/lists/archive_Packages" ]
  [ -f "$FIXTURE/lists/lock" ]
  [ "$3" = -o ]
  [ "$4" = 'APT::Update::Error-Mode=any' ]
  [ "$5" = update ]
  [ "$MODE" != update-failure ];;
 install)
  [ "$MODE" != install-failure ] || exit 100
  [ "$*" = 'install -y --no-install-recommends --no-remove firefox-esr' ]
  version=153.9.0esr-1
  if [ "$MODE" = wrong-package-failure ]; then version=156.0esr-1; fi
  echo "$version" > "$FIXTURE/installed"; chmod +x "$FIXTURE/installed";;
 *) exit 91;;
esac
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			run := func() ([]byte, error) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+mode, "CAGE_APT_CONFIG="+filepath.Join(dir, "apt.conf"))
				return cmd.CombinedOutput()
			}
			out, err := run()
			failed := strings.HasSuffix(mode, "failure")
			if (err != nil) != failed || strings.Contains(string(out), "continued") == failed {
				t.Fatalf("migration %s: %v %s", mode, err, out)
			}
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			if mode == "installed" && len(requests) != 0 {
				t.Fatal("installed Firefox package triggered network access")
			}
			if mode == "older" && !strings.Contains(string(requests), "install") {
				t.Fatal("old Firefox left installed")
			}
			if (mode == "update-failure" || mode == "unavailable-failure" || mode == "newer-failure") && strings.Contains(string(requests), "install") {
				t.Fatal("unsafe install attempted")
			}
			if mode == "missing" {
				if out, err := run(); err != nil {
					t.Fatalf("second startup: %v %s", err, out)
				}
				again, _ := os.ReadFile(filepath.Join(dir, "requests"))
				if string(again) != string(requests) {
					t.Fatal("second startup reinstalled Firefox package")
				}
			}
		})
	}
}

// Exercise APT's actual version matching and priorities with an offline flat
// repository. All indexes, preferences and installed packages are fixtures.
func TestFirefoxESRPackageSelection(t *testing.T) {
	skipGuestScriptOnWindows(t)
	if _, err := exec.LookPath("apt-get"); err != nil {
		t.Skip("requires Debian APT")
	}
	script := "set -euo pipefail\n" + toolVersions + "\n" + strings.ReplaceAll(guestTools, "/etc/apt/preferences.d", "$PWD/prefs") + `
export LC_ALL=C APT_CONFIG="$PWD/apt.conf"
mkdir -p prefs empty lists/partial repo cache/archives/partial
touch status
echo "deb [trusted=yes] file:$PWD/repo ./" > sources.list
cat > apt.conf <<CONFIG
Dir::Etc::main "/dev/null";
Dir::Etc::parts "$PWD/empty";
Dir::Etc::sourcelist "$PWD/sources.list";
Dir::Etc::sourceparts "$PWD/empty";
Dir::Etc::preferences "/dev/null";
Dir::Etc::preferencesparts "$PWD/prefs";
Dir::State "$PWD";
Dir::State::status "$PWD/status";
Dir::Cache "$PWD/cache";
APT::Sandbox::User "$(whoami)";
CONFIG
sudo() { "$@"; }
dpkg-query() { return 1; }
cage_pin_firefox
arch=$(dpkg --print-architecture)
for version in 156.0esr-1 153.9.0esr-1~deb13u1 153.8.0esr-1 140.0esr-1; do
  cat >>repo/Packages <<PACKAGE
Package: firefox-esr
Version: $version
Architecture: $arch
Filename: ./firefox-esr-$version.deb
Size: 500
SHA256: 1111111111111111111111111111111111111111111111111111111111111111
Description: Offline test

PACKAGE
done
apt-get update -qq
apt-cache policy firefox-esr
apt-get -s install firefox-esr | grep -F 'Inst firefox-esr (153.9.0esr-1~deb13u1 '
printf 'Package: firefox-esr\nStatus: install ok installed\nArchitecture: %s\nVersion: 153.8.0esr-1\nDescription: test\n\n' "$arch" >status
apt-get -s upgrade | grep -F 'Inst firefox-esr [153.8.0esr-1] (153.9.0esr-1~deb13u1 '
: >status
sed -i '/^$/q' repo/Packages
apt-get update -qq
apt-cache policy firefox-esr | grep -F 'Candidate: (none)'
`
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Firefox package selection: %v\n%s", err, out)
	}
}
