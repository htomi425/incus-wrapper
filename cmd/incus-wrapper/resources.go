package main

import (
	"cmp"
	"net/url"
	"slices"

	"github.com/htomi425/incus-wrapper/internal/incuspool"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

type resourceTab struct{ Kind, Label string }

var resourceTabs = []resourceTab{
	{"images", "Images"}, {"profiles", "Profiles"}, {"networks", "Networks"},
	{"storage-pools", "Storage pools"}, {"projects", "Projects"},
}

type inventory struct {
	Tabs          []resourceTab
	Label, Target string
	Members       []string
	Images        []imageRow
	Profiles      []profileRow
	Networks      []networkRow
	Pools         []poolRow
}

// Only expose display fields. Incus configs, devices, properties and used_by
// URLs can contain secrets or references to other projects.
type imageRow struct {
	Fingerprint  string   `json:"fingerprint"`
	Aliases      []string `json:"aliases"`
	Type         string   `json:"type"`
	Architecture string   `json:"architecture"`
	Size         int64    `json:"size"`
	Locations    []string `json:"locations,omitempty"`
}
type profileRow struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Devices     int    `json:"devices"`
}
type networkRow struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Managed   bool     `json:"managed"`
	Status    string   `json:"status"`
	Locations []string `json:"locations,omitempty"`
}
type poolRow struct {
	Name      string   `json:"name"`
	Driver    string   `json:"driver"`
	Status    string   `json:"status"`
	Locations []string `json:"locations,omitempty"`
}

func (v *view) listResources(client incus.InstanceServer, q url.Values) (any, error) {
	inv := &v.Inventory
	inv.Tabs = resourceTabs
	for _, tab := range resourceTabs {
		if tab.Kind == v.Screen {
			inv.Label = tab.Label
		}
	}
	targetable := v.Cluster && (v.Screen == "networks" || v.Screen == "storage-pools" || (v.Screen == "images" && client.HasExtension("image_locations")))
	if targetable {
		// Member discovery may be forbidden for a restricted certificate.
		members, err := client.GetClusterMemberNames()
		if err == nil {
			slices.Sort(members)
			inv.Members = members
		} else if q.Get("target") != "" {
			return nil, err
		}
	}
	inv.Target = q.Get("target")
	if len(q["target"]) > 1 || (inv.Target != "" && (!validName(inv.Target) || !slices.Contains(inv.Members, inv.Target))) {
		return nil, &incuspool.Error{Status: 400, Code: "invalid_target", Message: "Invalid cluster member"}
	}
	if inv.Target != "" {
		client = client.UseTarget(inv.Target)
	}
	switch v.Screen {
	case "images":
		return v.images(client)
	case "profiles":
		return v.profiles(client)
	case "networks":
		return v.networks(client)
	case "storage-pools":
		return v.pools(client)
	default:
		return v.Projects, nil
	}
}

// Incus can share resources from default into the requested project.
// Only accept these through the project-scoped list, never all-projects.
func (v *view) visibleProject(project string) bool {
	return project == "" || project == v.Project || project == api.ProjectDefaultName
}

// Image and pool lists are cluster-wide even when target is set.
func (i inventory) matches(locations []string) bool {
	return i.Target == "" || slices.Contains(locations, i.Target)
}

func (v *view) images(client incus.InstanceServer) ([]imageRow, error) {
	items, err := client.GetImages()
	if err != nil {
		return nil, err
	}
	rows := make([]imageRow, 0, len(items))
	for _, item := range items {
		if !v.visibleProject(item.Project) || !v.Inventory.matches(item.Locations) {
			continue
		}
		aliases := make([]string, 0, len(item.Aliases))
		for _, alias := range item.Aliases {
			aliases = append(aliases, alias.Name)
		}
		slices.Sort(aliases)
		rows = append(rows, imageRow{item.Fingerprint, aliases, item.Type, item.Architecture, item.Size, item.Locations})
	}
	slices.SortFunc(rows, func(a, b imageRow) int { return cmp.Compare(a.Fingerprint, b.Fingerprint) })
	v.Inventory.Images = rows
	return rows, nil
}
func (v *view) profiles(client incus.InstanceServer) ([]profileRow, error) {
	items, err := client.GetProfiles()
	if err != nil {
		return nil, err
	}
	rows := make([]profileRow, 0, len(items))
	for _, item := range items {
		if v.visibleProject(item.Project) {
			rows = append(rows, profileRow{item.Name, item.Description, len(item.Devices)})
		}
	}
	slices.SortFunc(rows, func(a, b profileRow) int { return cmp.Compare(a.Name, b.Name) })
	v.Inventory.Profiles = rows
	return rows, nil
}
func (v *view) networks(client incus.InstanceServer) ([]networkRow, error) {
	items, err := client.GetNetworks()
	if err != nil {
		return nil, err
	}
	rows := make([]networkRow, 0, len(items))
	for _, item := range items {
		// Unmanaged interfaces on the target have no locations.
		if v.visibleProject(item.Project) && (len(item.Locations) == 0 || v.Inventory.matches(item.Locations)) {
			rows = append(rows, networkRow{item.Name, item.Type, item.Managed, item.Status, item.Locations})
		}
	}
	slices.SortFunc(rows, func(a, b networkRow) int { return cmp.Compare(a.Name, b.Name) })
	v.Inventory.Networks = rows
	return rows, nil
}
func (v *view) pools(client incus.InstanceServer) ([]poolRow, error) {
	items, err := client.GetStoragePools()
	if err != nil {
		return nil, err
	}
	rows := make([]poolRow, 0, len(items))
	for _, item := range items {
		if v.Inventory.matches(item.Locations) {
			rows = append(rows, poolRow{item.Name, item.Driver, item.Status, item.Locations})
		}
	}
	slices.SortFunc(rows, func(a, b poolRow) int { return cmp.Compare(a.Name, b.Name) })
	v.Inventory.Pools = rows
	return rows, nil
}
