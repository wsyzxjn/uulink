//go:build !js

package dashboard

import (
	"cmp"
	"net/netip"
	"os"
	"slices"
	"syscall"

	psnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

func (a *app) loadDesktopPorts(d *portPicker) {
	d.loading = true
	allowLAN := a.AllowLAN
	go func() {
		services, err := discoverPorts(allowLAN)
		a.win.Update(func() {
			d.services, d.err, d.loading = services, err, false
		})
	}()
}

// Read the desktop's socket table locally. Process names never cross the control API.
func discoverPorts(allowLAN bool) ([]localService, error) {
	conns, err := psnet.Connections("inet")
	if err != nil {
		return nil, err
	}
	services := listeningServices(conns, allowLAN, int32(os.Getpid()))
	names := make(map[int32]string)
	for i, s := range services {
		if _, ok := names[s.pid]; !ok && s.pid > 0 {
			names[s.pid], _ = (&process.Process{Pid: s.pid}).Name()
		}
		services[i].name = names[s.pid]
	}
	return services, nil
}

func listeningServices(conns []psnet.ConnectionStat, allowLAN bool, self int32) []localService {
	var services []localService
	for _, conn := range conns {
		addr := conn.Laddr
		if conn.Pid == self || addr.Port == 0 || conn.Raddr.Port != 0 {
			continue
		}
		s := localService{host: addr.IP, port: int(addr.Port), pid: conn.Pid}
		switch {
		case conn.Type == syscall.SOCK_STREAM && conn.Status == "LISTEN":
			s.proto = "TCP"
		case conn.Type == syscall.SOCK_DGRAM:
			s.proto = "UDP"
		default:
			continue
		}
		// lsof reports wildcard binds as "*". Other platforms use the unspecified IP.
		ip, _ := netip.ParseAddr(addr.IP)
		switch {
		case addr.IP == "*" || ip.IsUnspecified():
			s.host = "*"
		case !ip.IsValid() || (!allowLAN && !ip.IsLoopback()):
			continue
		}
		services = append(services, s)
	}
	slices.SortFunc(services, func(a, b localService) int {
		return cmp.Or(cmp.Compare(a.port, b.port), cmp.Compare(a.proto, b.proto),
			cmp.Compare(a.host, b.host), cmp.Compare(a.pid, b.pid))
	})
	return slices.Compact(services)
}
