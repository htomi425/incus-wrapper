package guard

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/htomi425/incus-wrapper/internal/incuspool"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

func (g *Guard) dispatch(ctx context.Context, b binding) (incuspool.Operation, error) {
	return g.mutate(ctx, b, func(s incus.InstanceServer) (incus.Operation, error) {
		name := strings.TrimPrefix(b.target, b.host+"/")
		switch b.action {
		case deleteInstance:
			return s.DeleteInstance(name)
		case deleteSnapshot:
			return s.DeleteInstanceSnapshot(name, b.snapshot)
		case restoreSnapshot:
			_, etag, err := s.GetInstance(name)
			if err != nil {
				return nil, err
			}
			if etag == "" {
				return nil, errors.New("missing instance ETag")
			}
			return s.UpdateInstance(name, api.InstancePut{Restore: b.snapshot}, etag)
		case forceStop:
			return s.UpdateInstanceState(name, api.InstanceStatePut{Action: "stop", Force: true}, "")
		case "instance.start", "instance.stop", "instance.restart":
			return s.UpdateInstanceState(name, api.InstanceStatePut{Action: strings.TrimPrefix(b.action, "instance."), Timeout: 30}, "")
		default:
			return nil, errors.New("unknown mutation")
		}
	})
}

func (g *Guard) mutate(ctx context.Context, b binding, action func(incus.InstanceServer) (incus.Operation, error)) (incuspool.Operation, error) {
	hub, err := g.pool.ProjectHubContext(ctx, b.host, b.project)
	if err != nil {
		return incuspool.Operation{}, err
	}
	ready, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if err := hub.WaitReady(ready); err != nil {
		return incuspool.Operation{}, err
	}
	return hub.Mutate(func(s incus.InstanceServer) (incus.Operation, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return action(s)
	})
}
