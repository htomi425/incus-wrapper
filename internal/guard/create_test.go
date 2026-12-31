package guard

import (
	"github.com/lxc/incus/v7/shared/api"
	"strings"
	"testing"
)

func TestImageSource(t *testing.T) {
	in := createRequest{Name: "app", Type: "container", Source: imageSource{Type: "image", Fingerprint: strings.Repeat("a", 64)}}
	req, ok := in.build()
	if !ok || req.Source.Fingerprint != in.Source.Fingerprint || len(req.Devices) != 0 {
		t.Fatal("local image")
	}
	in.Source.Alias = "other"
	if _, ok := in.build(); ok {
		t.Fatal("ambiguous image")
	}
	for _, server := range []string{"https://", "https://example.org:65536", "http://example.org", "https://user@example.org", "https://example.org?q=x"} {
		s := imageSource{Type: "image", Server: server, Mode: "pull", Protocol: "incus", Alias: "test"}
		if s.valid() {
			t.Fatal("invalid remote")
		}
	}
}

func TestPoolOverride(t *testing.T) {
	req := api.InstancesPost{}
	req.Devices = api.DevicesMap{"root": {"type": "disk", "path": "/", "pool": "fast"}, "eth0": {"type": "nic", "network": "net", "name": "eth0"}}
	inherited := api.DevicesMap{"disk0": {"type": "disk", "path": "/", "pool": "slow", "size": "10GiB", "io.cache": "none"}, "lan0": {"type": "nic", "name": "eth0", "parent": "br0", "mtu": "1400", "security.mac_filtering": "true", "nictype": "bridged", "limits.max": "10Mbit"}}
	if err := applyDevices(&req, inherited); err != nil {
		t.Fatal(err)
	}
	disk := req.Devices["disk0"]
	if disk["size"] != "10GiB" || disk["pool"] != "fast" || disk["io.cache"] != "none" || req.Devices["lan0"]["network"] != "net" || req.Devices["lan0"]["parent"] != "" || req.Devices["lan0"]["mtu"] != "" || req.Devices["lan0"]["security.mac_filtering"] != "true" || req.Devices["lan0"]["limits.max"] != "10Mbit" || inherited["disk0"]["pool"] != "slow" || len(req.Devices) != 2 {
		t.Fatal("lost inherited devices")
	}
}
