package agy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	mode fs.FileMode
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return nil }

func mapEnv(vals map[string]string) func(string) string {
	return func(key string) string { return vals[key] }
}

func TestForceFileTokenStorageFromEnv(t *testing.T) {
	if ForceFileTokenStorageFromEnv(nil) {
		t.Fatal("nil getenv should return false")
	}
	for _, tc := range []struct {
		val  string
		want bool
	}{
		{"1", true},
		{" 1 ", true},
		{"true", true},
		{"TRUE", true},
		{" True ", true},
		{"0", false},
		{"false", false},
		{"", false},
		{"yes", false},
	} {
		if got := ForceFileTokenStorageFromEnv(mapEnv(map[string]string{EnvForceFileTokenStorage: tc.val})); got != tc.want {
			t.Errorf("ForceFileTokenStorageFromEnv(%q) = %t, want %t", tc.val, got, tc.want)
		}
	}
}

func TestBypassProbeDetectors(t *testing.T) {
	noStat := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	noRead := func(string) ([]byte, error) { return nil, os.ErrNotExist }
	socketStat := func(path string) (os.FileInfo, error) {
		if path == "/run/user/1000/bus" {
			return fakeFileInfo{name: "bus", mode: fs.ModeSocket}, nil
		}
		return nil, os.ErrNotExist
	}

	cases := []struct {
		name      string
		probe     bypassProbe
		want      bool
		wantDarSH bool
	}{
		{
			name:  "normal windows desktop",
			probe: bypassProbe{goos: "windows", getenv: mapEnv(nil)},
			want:  false,
		},
		{
			name:  "normal macos desktop",
			probe: bypassProbe{goos: "darwin", getenv: mapEnv(nil)},
			want:  false,
		},
		{
			name: "normal linux desktop with dbus env",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: false,
		},
		{
			name: "linux empty dbus env but valid socket",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(nil),
				getuid:   func() int { return 1000 },
				stat:     socketStat,
				readFile: noRead,
			},
			want: false,
		},
		{
			name: "linux empty dbus env and missing socket",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(nil),
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux disabled dbus and non-socket file",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "disabled:"}),
				getuid: func() int { return 1000 },
				stat: func(path string) (os.FileInfo, error) {
					if path == "/run/user/1000/bus" {
						return fakeFileInfo{name: "bus", mode: 0o600}, nil
					}
					return nil, os.ErrNotExist
				},
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux none dbus and missing socket",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "none:"}),
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name:  "force file env on windows",
			probe: bypassProbe{goos: "windows", getenv: mapEnv(map[string]string{EnvForceFileTokenStorage: "1"})},
			want:  true,
		},
		{
			name:  "force file env true on darwin",
			probe: bypassProbe{goos: "darwin", getenv: mapEnv(map[string]string{EnvForceFileTokenStorage: "true"})},
			want:  true,
		},
		{
			name:  "android always bypassed",
			probe: bypassProbe{goos: "android", getenv: mapEnv(nil)},
			want:  true,
		},
		{
			name: "linux ssh bypassed",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(map[string]string{"SSH_CONNECTION": "1.2.3.4 1 2 22", "DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name:  "windows ssh bypassed",
			probe: bypassProbe{goos: "windows", getenv: mapEnv(map[string]string{"SSH_CLIENT": "1.2.3.4 1 22"})},
			want:  true,
		},
		{
			name:      "darwin ssh keeps primary flag with darwinSSH signal",
			probe:     bypassProbe{goos: "darwin", getenv: mapEnv(map[string]string{"SSH_TTY": "/dev/ttys001"})},
			want:      false,
			wantDarSH: true,
		},
		{
			name:      "darwin ssh with force file is bypassed",
			probe:     bypassProbe{goos: "darwin", getenv: mapEnv(map[string]string{"SSH_TTY": "/dev/ttys001", EnvForceFileTokenStorage: "1"})},
			want:      true,
			wantDarSH: true,
		},
		{
			name: "linux wsl env",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(map[string]string{"WSL_DISTRO_NAME": "Ubuntu", "DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux wsl osrelease",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid: func() int { return 1000 },
				stat:   noStat,
				readFile: func(path string) ([]byte, error) {
					if path == "/proc/sys/kernel/osrelease" {
						return []byte("5.15.146.1-microsoft-standard-WSL2"), nil
					}
					return nil, os.ErrNotExist
				},
			},
			want: true,
		},
		{
			name: "linux dockerenv container",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid: func() int { return 1000 },
				stat: func(path string) (os.FileInfo, error) {
					if path == "/.dockerenv" {
						return fakeFileInfo{name: ".dockerenv"}, nil
					}
					return nil, os.ErrNotExist
				},
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux cgroup kubepods container",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid: func() int { return 1000 },
				stat:   noStat,
				readFile: func(path string) ([]byte, error) {
					if path == "/proc/1/cgroup" {
						return []byte("0::/kubepods/burstable/pod123"), nil
					}
					return nil, errors.New("not found")
				},
			},
			want: true,
		},
		{
			name: "linux cgroup docker container",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid: func() int { return 1000 },
				stat:   noStat,
				readFile: func(path string) ([]byte, error) {
					if path == "/proc/1/cgroup" {
						return []byte("0::/system.slice/docker-abc.scope"), nil
					}
					return nil, os.ErrNotExist
				},
			},
			want: true,
		},
		{
			name: "linux cgroup containerd container",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid: func() int { return 1000 },
				stat:   noStat,
				readFile: func(path string) ([]byte, error) {
					if path == "/proc/1/cgroup" {
						return []byte("0::/containerd/sandbox"), nil
					}
					return nil, os.ErrNotExist
				},
			},
			want: true,
		},
		{
			name: "linux wsl interop env",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(map[string]string{"WSL_INTEROP": "/run/WSL/1_interop", "DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux wsl-only osrelease",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}),
				getuid: func() int { return 1000 },
				stat:   noStat,
				readFile: func(path string) ([]byte, error) {
					if path == "/proc/sys/kernel/osrelease" {
						return []byte("6.6.0-custom-wsl"), nil
					}
					return nil, os.ErrNotExist
				},
			},
			want: true,
		},
		{
			name: "linux custom XDG_RUNTIME_DIR with valid bus socket",
			probe: bypassProbe{
				goos:   "linux",
				getenv: mapEnv(map[string]string{"XDG_RUNTIME_DIR": "/tmp/custom-xdg"}),
				getuid: func() int { return 1000 },
				stat: func(path string) (os.FileInfo, error) {
					if path == filepath.Join("/tmp/custom-xdg", "bus") {
						return fakeFileInfo{name: "bus", mode: fs.ModeSocket}, nil
					}
					return nil, os.ErrNotExist
				},
				readFile: noRead,
			},
			want: false,
		},
		{
			name: "linux custom XDG_RUNTIME_DIR missing bus ignores /run/user/<uid>/bus",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   mapEnv(map[string]string{"XDG_RUNTIME_DIR": "/tmp/isolated-xdg"}),
				getuid:   func() int { return 1000 },
				stat:     socketStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux nil getenv with missing dbus socket is bypassed",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   nil,
				getuid:   func() int { return 1000 },
				stat:     noStat,
				readFile: noRead,
			},
			want: true,
		},
		{
			name: "linux nil getenv with valid /run/user/<uid>/bus is not bypassed",
			probe: bypassProbe{
				goos:     "linux",
				getenv:   nil,
				getuid:   func() int { return 1000 },
				stat:     socketStat,
				readFile: noRead,
			},
			want: false,
		},
		{
			name: "darwin ignores linux-only wsl container and dbus detectors",
			probe: bypassProbe{
				goos:   "darwin",
				getenv: mapEnv(map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}),
				getuid: func() int { return 501 },
				stat: func(path string) (os.FileInfo, error) {
					if path == "/.dockerenv" {
						return fakeFileInfo{name: ".dockerenv"}, nil
					}
					return nil, os.ErrNotExist
				},
				readFile: noRead,
			},
			want: false,
		},
		{
			name: "windows ignores linux-only wsl and dbus detectors",
			probe: bypassProbe{
				goos:     "windows",
				getenv:   mapEnv(map[string]string{"WSL_DISTRO_NAME": "Ubuntu", "DBUS_SESSION_BUS_ADDRESS": "disabled:"}),
				stat:     noStat,
				readFile: noRead,
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.probe.keyringBypassed(); got != tc.want {
				t.Errorf("keyringBypassed() = %t, want %t", got, tc.want)
			}
			if got := tc.probe.isDarwinSSH(); got != tc.wantDarSH {
				t.Errorf("isDarwinSSH() = %t, want %t", got, tc.wantDarSH)
			}
		})
	}
}

func TestIsolatedAgyEnv(t *testing.T) {
	home := filepath.Join(t.TempDir(), "isolated")
	base := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/real/home",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		"XDG_RUNTIME_DIR=/run/user/1000",
		"FORCE_COLOR=1",
		"CLICOLOR_FORCE=1",
		"NO_COLOR=0",
		"AGY_AUTH_UNIFIED=1",
		"AGY_CLI_FORCE_FILE_TOKEN_STORAGE=0",
		"AGY_UNIFIED_LOGIN=0",
		"AGY_ADC_AUTH=1",
		"ANTIGRAVITY_GEMINI_DIR=/real/gemini",
		"GEMINI_HOME=/real/gemini-home",
		"ANTIGRAVITY_APP_DATA_DIR=/real/appdata",
		"ANTIGRAVITY_CONFIG_REL_DIR=.custom",
		"ANTIGRAVITY_CREDENTIAL_SCOPE=corp",
		"ANTIGRAVITY_PROJECT_ID=leaked-proj",
		"GEMINI_DEFAULT_PROJECT=leaked-proj",
		"GOOGLE_CLOUD_PROJECT=leaked-proj",
		"GOOGLE_CLOUD_LOCATION=us-central1",
		"GOOGLE_CLOUD_REGION=us",
		"GOOGLE_CLOUD_QUOTA_PROJECT=leaked-quota",
		"CLOUDSDK_CORE_PROJECT=leaked-sdk",
		"CLOUDSDK_CONFIG=/real/gcloud",
		"CLOUDSDK_CORE_ACCOUNT=host@example.com",
		"CLOUDSDK_ACTIVE_CONFIG_NAME=corp",
		"GEMINI_API_KEY=placeholder",
		"GOOGLE_APPLICATION_CREDENTIALS=/real/adc.json",
		"AGY_LLM_GATEWAY_URL=https://gateway.invalid",
		"AGY_LLM_GATEWAY_API_KEY=placeholder",
		"AGY_LLM_GATEWAY_CUSTOM=1",
		"KEEP_ME=yes",
	}

	toMap := func(entries []string) map[string]string {
		m := make(map[string]string, len(entries))
		for _, entry := range entries {
			k, v, ok := strings.Cut(entry, "=")
			if !ok {
				t.Fatalf("invalid env entry %q", entry)
			}
			m[k] = v
		}
		return m
	}

	noColorEnv := toMap(IsolatedAgyEnv(base, home, true))
	if noColorEnv["PATH"] != "/usr/bin:/bin" || noColorEnv["KEEP_ME"] != "yes" {
		t.Fatalf("unexpected preserved vars: %+v", noColorEnv)
	}
	if noColorEnv["HOME"] != home || noColorEnv["USERPROFILE"] != home || noColorEnv[EnvForceFileTokenStorage] != "1" || noColorEnv["NO_COLOR"] != "1" {
		t.Fatalf("unexpected control vars: %+v", noColorEnv)
	}
	for _, key := range []string{
		"FORCE_COLOR", "CLICOLOR_FORCE",
		"AGY_AUTH_UNIFIED", "AGY_UNIFIED_LOGIN", "AGY_ADC_AUTH",
		"ANTIGRAVITY_GEMINI_DIR", "GEMINI_HOME", "ANTIGRAVITY_APP_DATA_DIR", "ANTIGRAVITY_CONFIG_REL_DIR", "ANTIGRAVITY_CREDENTIAL_SCOPE",
		"ANTIGRAVITY_PROJECT_ID", "GEMINI_DEFAULT_PROJECT", "GOOGLE_CLOUD_PROJECT", "GOOGLE_CLOUD_LOCATION", "GOOGLE_CLOUD_REGION", "GOOGLE_CLOUD_QUOTA_PROJECT",
		"CLOUDSDK_CORE_PROJECT", "CLOUDSDK_CONFIG", "CLOUDSDK_CORE_ACCOUNT", "CLOUDSDK_ACTIVE_CONFIG_NAME",
		"GEMINI_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS",
		"AGY_LLM_GATEWAY_URL", "AGY_LLM_GATEWAY_API_KEY", "AGY_LLM_GATEWAY_CUSTOM",
	} {
		if _, ok := noColorEnv[key]; ok {
			t.Errorf("expected %s to be stripped when noColor=true", key)
		}
	}

	interactiveEnv := toMap(IsolatedAgyEnv(base, home, false))
	if interactiveEnv["FORCE_COLOR"] != "1" || interactiveEnv["NO_COLOR"] != "0" {
		t.Fatalf("expected interactive env to preserve color vars, got FORCE_COLOR=%q NO_COLOR=%q", interactiveEnv["FORCE_COLOR"], interactiveEnv["NO_COLOR"])
	}
	for _, key := range []string{"AGY_ADC_AUTH", "GEMINI_API_KEY", "ANTIGRAVITY_GEMINI_DIR", "AGY_LLM_GATEWAY_URL"} {
		if _, ok := interactiveEnv[key]; ok {
			t.Errorf("expected %s to be stripped when noColor=false", key)
		}
	}
}
