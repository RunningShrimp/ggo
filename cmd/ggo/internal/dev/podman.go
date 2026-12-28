package dev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"time"
)

const prefix = "io.ggo.dev."

type hostPort struct {
	Host     int    `json:"host_port"`
	IP       string `json:"host_ip"`
	Range    int
	Protocol string
}
type instance struct {
	ID, State string
	Names     []string
	Labels    map[string]string
	Ports     []hostPort
}

func (r *Runner) pod(ctx context.Context, env map[string]string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Env = append(cmd.Environ(), envList(env)...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("podman %s: %w", args[0], err)
	}
	return out, nil
}

// Mutations use the ID inspected with the labels, never a replaceable name.
func (r *Runner) current(ctx context.Context) (map[string]instance, error) {
	raw, err := r.pod(ctx, nil, "ps", "-a", "--format", "json")
	var list []instance
	if err == nil {
		err = json.Unmarshal(raw, &list)
	}
	if err != nil {
		return nil, err
	}
	found := map[string]instance{}
	for _, i := range list {
		for name, c := range r.deps {
			if slices.Contains(i.Names, c.name) {
				if i.Labels[prefix+"project"] != r.cfg.Project || i.Labels[prefix+"dir_hash"] != r.dirHash || i.Labels[prefix+"service"] != name || i.ID == "" {
					return nil, fmt.Errorf("unowned container %s", c.name)
				}
				found[name] = i
			}
		}
	}
	return found, nil
}

type PortConflict struct {
	Port            int
	Network, Reason string
}

func (r *Runner) CheckPorts(ctx context.Context) ([]PortConflict, error) {
	live, err := r.current(ctx)
	if err != nil {
		return nil, err
	}
	var out []PortConflict
	for _, p := range slices.Sorted(maps.Keys(r.ports)) {
		owner := live[r.ports[p]]
		for _, target := range []struct{ network, addr, ip string }{{"tcp4", address(p), "127.0.0.1"}, {"tcp6", fmt.Sprintf("[::1]:%d", p), "::1"}} {
			listener, err := new(net.ListenConfig).Listen(ctx, target.network, target.addr)
			if err == nil {
				_ = listener.Close()
				continue
			}
			if target.network == "tcp6" && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)) {
				continue
			}
			if owner.State == "running" && slices.ContainsFunc(owner.Ports, func(v hostPort) bool {
				return v.Protocol == "tcp" && v.IP == target.ip && p >= v.Host && p-v.Host < max(v.Range, 1)
			}) {
				continue
			}
			out = append(out, PortConflict{p, target.network, err.Error()})
		}
	}
	return out, ctx.Err()
}

func (r *Runner) remove(ctx context.Context, i instance) error {
	if i.ID == "" {
		return nil
	}
	if i.State == "running" {
		if _, err := r.pod(ctx, nil, "stop", "--", i.ID); err != nil {
			return err
		}
	}
	_, err := r.pod(ctx, nil, "rm", "--", i.ID)
	return err
}

func (r *Runner) ensure(ctx context.Context) error {
	conflicts, err := r.CheckPorts(ctx)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return fmt.Errorf("port conflicts %v; check lsof -iTCP:%d -sTCP:LISTEN", conflicts, conflicts[0].Port)
	}
	live, err := r.current(ctx)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(r.deps)) {
		c, i := r.deps[name], live[name]
		if i.State != "running" || i.Labels[prefix+"spec_hash"] != c.hash {
			if err := r.remove(ctx, i); err != nil {
				return err
			}
			args := []string{"run", "-d", "--name", c.name, "--label", prefix + "project=" + r.cfg.Project, "--label", prefix + "dir_hash=" + r.dirHash, "--label", prefix + "service=" + name, "--label", prefix + "spec_hash=" + c.hash}
			for _, p := range slices.Sorted(maps.Keys(c.ports)) {
				args = append(args, "-p", fmt.Sprintf("%s:%d", net.JoinHostPort(c.bindHost, strconv.Itoa(p)), c.ports[p]))
			}
			for _, k := range slices.Sorted(maps.Keys(c.Env)) {
				args = append(args, "--env", k)
			}
			args = append(args, "--", c.Image)
			if _, err := r.pod(ctx, c.Env, append(args, c.Args...)...); err != nil {
				return err
			}
		}
		err = retry(ctx, 90*time.Second, func(ctx context.Context) bool {
			if len(c.Healthcheck) > 0 {
				_, err := r.pod(ctx, nil, append([]string{"exec", "--", c.name}, c.Healthcheck...)...)
				return err == nil
			}
			conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp4", address(c.Port))
			return err == nil && conn.Close() == nil
		})
		if err != nil {
			return fmt.Errorf("waiting for %s: %w", name, err)
		}
	}
	return nil
}

func retry(ctx context.Context, d time.Duration, ok func(context.Context) bool) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for !ok(ctx) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return nil
}
