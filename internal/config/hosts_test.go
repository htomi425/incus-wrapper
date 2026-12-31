package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const local = `hosts:
  - id: local
    display_name: Example
    mode: standalone
    transport: unix
    unix_socket: /run/incus/unix.socket
    default_project: default
    tags: [local]
    read_only: true
`

func write(t *testing.T, path, body string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func registry(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	key := write(t, filepath.Join(dir, "client.key"), "sentinel", 0600)
	write(t, filepath.Join(dir, "client.crt"), "fixture", 0644)
	write(t, filepath.Join(dir, "ca.crt"), "fixture", 0644)
	return local + fmt.Sprintf(`  - id: remote
    mode: cluster
    transport: tls
    endpoint: "https://cluster.example.org:8443"
    tls:
      ca_file: %[1]s/ca.crt
      client_cert_file: %[1]s/client.crt
      client_key_file: %[1]s/client.key
`, dir), key
}

func load(t *testing.T, body string, opts Options) ([]Host, error) {
	t.Helper()
	return LoadHosts(write(t, filepath.Join(t.TempDir(), "hosts.yaml"), body, 0600), opts)
}

func TestHosts(t *testing.T) {
	body, key := registry(t)
	for _, s := range []string{body, strings.Replace(body, ":8443", ":65535", 1), strings.Replace(body, ":8443", "", 1), strings.Replace(body, "ca_file: "+filepath.Join(filepath.Dir(key), "ca.crt"), "server_fingerprint: "+strings.Repeat("ab", 32), 1)} {
		hosts, err := load(t, s, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(hosts) != 2 || !hosts[0].ReadOnly || hosts[0].DefaultProject != "default" || hosts[0].Tags[0] != "local" || hosts[1].ReadOnly || hosts[1].TLS.ClientKeyFile != key {
			t.Fatal("unexpected host fields")
		}
	}
}

func TestKeyPermissions(t *testing.T) {
	body, key := registry(t)
	link := key + ".link"
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}
	body = strings.Replace(body, key, link, 1)
	for _, tc := range []struct {
		mode    os.FileMode
		dev, ok bool
	}{
		{0400, false, true}, {0600, false, true}, {0700, false, false}, {0640, false, false}, {0604, false, false}, {0601, false, false}, {0644, false, false}, {0644, true, true}, {0000, true, false},
	} {
		t.Run(fmt.Sprintf("%04o/dev=%t", tc.mode, tc.dev), func(t *testing.T) {
			if err := os.Chmod(key, tc.mode); err != nil {
				t.Fatal(err)
			}
			_, err := load(t, body, Options{DevAllowInsecureKeyPermissions: tc.dev})
			if (err == nil) != tc.ok {
				t.Fatalf("want success=%t, got %v", tc.ok, err)
			}
			if err != nil && strings.Contains(err.Error(), "sentinel") {
				t.Fatal("key leaked")
			}
		})
	}
}

func TestInvalidHosts(t *testing.T) {
	body, key := registry(t)
	for name, s := range map[string]string{
		"null":                 "hosts: [null]",
		"blank read_only":      strings.Replace(local, "true", "", 1),
		"null read_only":       strings.Replace(local, "true", "null", 1),
		"mixed null":           local + "  - null\n",
		"overflow":             strings.Replace(body, ":8443", ":65536", 1),
		"zero":                 strings.Replace(body, ":8443", ":0", 1),
		"empty port":           strings.Replace(body, ":8443", ":", 1),
		"empty":                "",
		"multiple":             local + "---\n" + local,
		"current directory id": strings.Replace(body, "id: remote", "id: '.'", 1),
		"parent directory id":  strings.Replace(body, "id: remote", "id: '..'", 1),
		"duplicate":            strings.Replace(body, "id: remote", "id: local", 1),
		"typo":                 strings.Replace(local, "read_only", "readonly", 1),
		"passphrase":           local + "    passphrase: sentinel\n",
		"malformed":            strings.Replace(local, "true", "sentinel", 1),
		"mode":                 strings.Replace(local, "standalone", "unknown", 1),
		"transport":            strings.Replace(local, "transport: unix", "transport: tcp", 1),
		"socket":               strings.Replace(local, "/run", "run", 1),
		"mixed":                local + "    endpoint: https://example.org\n",
		"credentials":          strings.Replace(body, "https://", "https://user:sentinel@", 1),
		"http":                 strings.Replace(body, "https:", "http:", 1),
		"missing key":          strings.Replace(body, key, key+".missing", 1),
		"directory":            strings.Replace(body, key, filepath.Dir(key), 1),
		"missing cert":         strings.Replace(body, "client.crt", "missing.crt", 1),
		"missing ca":           strings.Replace(body, "ca.crt", "missing.crt", 1),
		"both":                 body + "      server_fingerprint: " + strings.Repeat("ab", 32) + "\n",
		"bad pin":              strings.Replace(body, "ca_file", "server_fingerprint", 1),
	} {
		t.Run(name, func(t *testing.T) {
			hosts, err := load(t, s, Options{DevAllowInsecureKeyPermissions: true})
			if err == nil || hosts != nil {
				t.Fatal("invalid config accepted")
			}
			if strings.Contains(err.Error(), "sentinel") {
				t.Fatal("input leaked")
			}
		})
	}
}
