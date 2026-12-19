// Package scanner discovers devices on the local network by TCP-dialing
// common energy-device ports (Modbus 502 and 6607, MQTT 1883, HTTP 80, HTTPS 8443)
// across all /24 subnets attached to non-loopback, non-virtual interfaces.
//
// Used by the bootstrap wizard to help users find their inverters/meters
// and by the settings UI for re-scanning.
package scanner

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// Name lookups are best-effort and must not stretch a scan. Both run
	// concurrently per address, and at most one further mDNS round follows.
	mdnsLookupTimeout    = 900 * time.Millisecond
	unicastLookupTimeout = 800 * time.Millisecond
)

// The three name probes, swappable so the preference order can be tested
// without a LAN, a responder or a DNS server.
var (
	probeReverseMDNS = reverseMDNS
	probeVerifyLocal = verifiedLocalName
	probeReverseDNS  = func(ctx context.Context, resolver *net.Resolver, ip string) string {
		hosts, err := resolver.LookupAddr(ctx, ip)
		if err != nil || len(hosts) == 0 {
			return ""
		}
		return strings.TrimSuffix(hosts[0], ".")
	}
)

// FoundDevice is one open port discovered on the local network.
type FoundDevice struct {
	IP        string `json:"ip"`
	Hostname  string `json:"hostname,omitempty"`
	Port      int    `json:"port"`
	Protocol  string `json:"protocol"` // "modbus", "mqtt", "http", "https"
	LatencyMs int    `json:"latency_ms"`
}

// wellKnownPorts maps TCP ports to protocol names.
var wellKnownPorts = map[int]string{
	502:  "modbus",
	503:  "modbus", // common TCP-proxy port for inverters and batteries
	1502: "modbus", // solaredge-proxy default
	6607: "modbus", // Huawei Smart Dongle, once Modbus TCP is enabled in FusionSolar
	1883: "mqtt",
	80:   "http",
	8443: "https", // NIBE S-series Local REST API + other on-prem HTTPS device APIs
}

// Scan probes all /24 subnets on local interfaces for open ports.
// Results are sorted by IP then port. The context controls cancellation.
func Scan(ctx context.Context) ([]FoundDevice, error) {
	subnets, err := localSubnets()
	if err != nil {
		return nil, fmt.Errorf("enumerate subnets: %w", err)
	}
	if len(subnets) == 0 {
		return nil, nil
	}

	slog.Info("network scan starting", "subnets", len(subnets))

	var ports []int
	for p := range wellKnownPorts {
		ports = append(ports, p)
	}

	var (
		mu    sync.Mutex
		found []FoundDevice
		wg    sync.WaitGroup
		sem   = make(chan struct{}, 64) // concurrency limiter
	)

	for _, subnet := range subnets {
		hosts := subnetHosts(subnet)
		for _, ip := range hosts {
			for _, port := range ports {
				// Check cancellation before launching work.
				select {
				case <-ctx.Done():
					goto done
				default:
				}

				wg.Add(1)
				go func(ip string, port int) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()

					if dev, ok := probe(ctx, ip, port); ok {
						mu.Lock()
						found = append(found, dev)
						mu.Unlock()
					}
				}(ip, port)
			}
		}
	}

done:
	wg.Wait()

	sort.Slice(found, func(i, j int) bool {
		if found[i].IP != found[j].IP {
			return found[i].IP < found[j].IP
		}
		return found[i].Port < found[j].Port
	})
	resolveHostnames(ctx, found)

	slog.Info("network scan complete", "found", len(found))
	return found, nil
}

// resolveHostnames adds best-effort reverse DNS/mDNS labels without making a
// missing name fail the scan. Each IP is resolved once and all lookups run in
// parallel, so the extra latency is bounded by the slowest lookup.
func resolveHostnames(ctx context.Context, devices []FoundDevice) {
	var resolver net.Resolver
	names := make(map[string]string)
	seen := make(map[string]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, d := range devices {
		if seen[d.IP] {
			continue
		}
		seen[d.IP] = true
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			name := lookupName(ctx, &resolver, ip)
			if name != "" {
				mu.Lock()
				names[ip] = name
				mu.Unlock()
			}
		}(d.IP)
	}
	wg.Wait()
	for i := range devices {
		devices[i].Hostname = names[devices[i].IP]
	}
}

// lookupName picks the best name for ip, preferring one the device confirms
// resolves back to itself.
//
// The preference is the whole point, and it used to run the other way round.
// Unicast reverse DNS is answered by the router, which hands back its own
// label for the lease — "zap-000064963cd51edc.localdomain" on a UniFi
// network. That is a display string: it resolves only while that router is
// the resolver, and it does not follow the device anywhere. A ".local" name
// belongs to the device and survives a new DHCP lease, which is exactly why
// the setup wizard offers it as the address to save. Asking unicast first
// meant the good name was never even looked for on any network whose router
// answers PTR, which is most of them.
func lookupName(ctx context.Context, resolver *net.Resolver, ip string) string {
	var mdnsName, unicastName string
	var wg sync.WaitGroup
	wg.Add(2)
	// Independent queries on separate transports, so the scan waits for the
	// slower of the two rather than for both in turn.
	go func() {
		defer wg.Done()
		c, cancel := context.WithTimeout(ctx, mdnsLookupTimeout)
		defer cancel()
		mdnsName = probeReverseMDNS(c, ip)
	}()
	go func() {
		defer wg.Done()
		c, cancel := context.WithTimeout(ctx, unicastLookupTimeout)
		defer cancel()
		unicastName = probeReverseDNS(c, resolver, ip)
	}()
	wg.Wait()

	// A reverse mDNS answer is still untrusted input. Resolve every candidate
	// forward and keep it only when it maps back to the scanned address.
	if label := hostLabel(firstNonEmpty(mdnsName, unicastName)); label != "" && ctx.Err() == nil {
		c, cancel := context.WithTimeout(ctx, mdnsLookupTimeout)
		defer cancel()
		if verified := probeVerifyLocal(c, label, ip); verified != "" {
			return verified
		}
	}
	// Do not let an unverified reverse mDNS name reach the wizard as a
	// dialable ".local" address. The router's label is still useful display
	// text when it is not itself a ".local" name.
	if isLocalName(mdnsName) {
		if isLocalName(unicastName) {
			return ""
		}
		return unicastName
	}
	// Nothing the device owns. Return the router's label as a display name;
	// the wizard knows not to save a non-".local" name as an address.
	if isLocalName(unicastName) {
		return mdnsName
	}
	return firstNonEmpty(mdnsName, unicastName)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// probe tries to TCP-connect to ip:port with a 500 ms timeout.
func probe(ctx context.Context, ip string, port int) (FoundDevice, bool) {
	addr := fmt.Sprintf("%s:%d", ip, port)
	start := time.Now()

	d := net.Dialer{Timeout: 500 * time.Millisecond}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return FoundDevice{}, false
	}
	latency := time.Since(start).Milliseconds()
	conn.Close()

	return FoundDevice{
		IP:        ip,
		Port:      port,
		Protocol:  wellKnownPorts[port],
		LatencyMs: int(latency),
	}, true
}

// localSubnets returns the /24 prefix for each IPv4 address on
// non-loopback, non-virtual interfaces.
func localSubnets() ([]net.IPNet, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	var subnets []net.IPNet

	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		// Skip common virtual/container interfaces.
		if containerInterface(iface.Name) {
			continue
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil {
				continue
			}
			// Force /24 regardless of actual mask.
			prefix := fmt.Sprintf("%d.%d.%d", ip4[0], ip4[1], ip4[2])
			if seen[prefix] {
				continue
			}
			seen[prefix] = true
			subnets = append(subnets, net.IPNet{
				IP:   net.IPv4(ip4[0], ip4[1], ip4[2], 0),
				Mask: net.CIDRMask(24, 32),
			})
		}
	}

	// Include small private routed networks, preserving their real masks. A
	// routed /28 must never be expanded into a /24 scan outside that route.
	for _, routed := range routedSubnets() {
		ip4 := routed.IP.To4()
		ones, bits := routed.Mask.Size()
		if ip4 == nil || bits != 32 || !isPrivateV4(ip4) || ones < 24 || ones > 28 {
			continue
		}
		routed.IP = ip4.Mask(routed.Mask)
		duplicate := false
		for _, existing := range subnets {
			existingOnes, _ := existing.Mask.Size()
			if existingOnes <= ones && existing.Contains(routed.IP) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			subnets = append(subnets, routed)
		}
	}
	return subnets, nil
}

// containerInterface says a network interface belongs to the computer's own
// containers or to its container OS, not to the home: Docker's and libvirt's
// bridges and pairs, and balenaOS's bridge, supervisor network, VPN and DNS.
// Nothing a home's device answers on is behind one.
func containerInterface(name string) bool {
	name = strings.ToLower(name)
	for _, prefix := range []string{"docker", "br-", "veth", "virbr", "balena", "supervisor", "resin-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func isPrivateV4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return ip4[0] == 10 ||
		(ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31) ||
		(ip4[0] == 192 && ip4[1] == 168)
}

// subnetHosts returns usable IPv4 host addresses for a /24../30 subnet.
func subnetHosts(subnet net.IPNet) []string {
	base := subnet.IP.To4()
	if base == nil {
		return nil
	}
	ones, bits := subnet.Mask.Size()
	if bits != 32 || ones < 24 || ones > 30 {
		return nil
	}
	network := base.Mask(subnet.Mask)
	count := 1 << (32 - ones)
	hosts := make([]string, 0, count-2)
	start := uint32(network[0])<<24 | uint32(network[1])<<16 | uint32(network[2])<<8 | uint32(network[3])
	for offset := 1; offset < count-1; offset++ {
		v := start + uint32(offset)
		hosts = append(hosts, fmt.Sprintf("%d.%d.%d.%d", byte(v>>24), byte(v>>16), byte(v>>8), byte(v)))
	}
	return hosts
}
