package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"simple-llm-interface/util"
	"strings"
	"syscall"
	"time"
)

// Waking the computer with the AI server, for when the app runs elsewhere (nas/).
//
// A wake packet has to be broadcast on the home network, which a container on
// Docker's own network can't do. So a second container on the host's network,
// started as "/app wake-helper", sends it. The app reaches it through a socket
// file, so nothing extra listens on the network.

const (
	wakeProbe   = 1500 * time.Millisecond // how soon a computer that is awake answers
	wakeEvery   = 5 * time.Second         // between wake packets while waiting
	wakeTimeout = 90 * time.Second
	// A refused connection means the computer is awake without the AI server. It
	// may still be starting, but usually it is off.
	refusedTimeout = 20 * time.Second
)

var errAsleep = errors.New("the computer with the AI server did not wake up")
var errServerOff = errors.New("the computer is awake, but the AI server is not running")

// canWake reports whether waking is set up.
func canWake() bool {
	return os.Getenv("WAKE_MAC") != "" && os.Getenv("WAKE_SOCKET") != ""
}

// dialServer checks whether the AI server's port answers.
func dialServer(ctx context.Context, baseURL string, timeout time.Duration) error {
	u, err := url.Parse(baseURL)
	if err != nil {
		return err
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443"}[u.Scheme]
		if port == "" {
			port = "80"
		}
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return err
	}
	return conn.Close()
}

// ensureAwake returns once the AI server can be reached, waking its computer if
// needed. waking is called once if that takes a while.
func ensureAwake(ctx context.Context, baseURL string, waking func()) error {
	if !canWake() || dialServer(ctx, baseURL, wakeProbe) == nil {
		return nil // without waking, the request itself shows what is wrong
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	waking()
	log.Print("wake: the AI server doesn't answer, waking its computer")
	start := time.Now()
	var lastPacket, refusedSince time.Time
	for {
		if time.Since(lastPacket) >= wakeEvery {
			lastPacket = time.Now()
			if err := askWakeHelper(os.Getenv("WAKE_SOCKET")); err != nil {
				log.Printf("wake: helper: %v", err)
			}
		}
		err := dialServer(ctx, baseURL, 2*time.Second)
		if err == nil {
			log.Printf("wake: the AI server answers after %s", time.Since(start).Round(time.Second))
			// Connections from before the sleep are dead.
			http.DefaultClient.CloseIdleConnections()
			return nil
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			refusedSince = time.Time{}
		} else if refusedSince.IsZero() {
			refusedSince = time.Now()
		} else if time.Since(refusedSince) > refusedTimeout {
			return errServerOff
		}
		if time.Since(start) > wakeTimeout {
			return errAsleep
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func askWakeHelper(socket string) error {
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return err
	}
	return conn.Close() // connecting is the whole request
}

// runWakeHelper sends a wake packet for every connection to the socket. The
// address is fixed here, so the app can't be used to wake anything else.
func runWakeHelper() {
	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	socket := os.Getenv("WAKE_SOCKET")
	if os.Getenv("WAKE_MAC") == "" {
		log.Print("wake-helper: WAKE_MAC is not set, so nothing to do")
		<-stop.Done()
		return
	}
	packet, err := wakePacket(os.Getenv("WAKE_MAC"))
	if err != nil {
		log.Fatalf("wake-helper: WAKE_MAC: %v", err)
	}
	os.Remove(socket) // left behind by an earlier run
	l, err := net.Listen("unix", socket)
	if err != nil {
		log.Fatalf("wake-helper: %v", err)
	}
	context.AfterFunc(stop, func() { l.Close() })
	log.Print("wake-helper: ready")
	serveWake(l, func() error { return broadcast(packet, 9) })
}

func serveWake(l net.Listener, send func() error) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		conn.Close()
		if err := send(); err != nil {
			log.Printf("wake-helper: %v", err)
		} else {
			log.Print("wake-helper: wake packet sent")
		}
	}
}

// wakePacket builds the "magic packet": six bytes FF and the address 16 times.
func wakePacket(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return nil, err
	}
	if len(hw) != 6 {
		return nil, errors.New("must have six parts, like 00:11:22:33:44:55")
	}
	return []byte(strings.Repeat("\xff", 6) + strings.Repeat(string(hw), 16)), nil
}

// broadcast sends packet on every IPv4 network this computer is in.
func broadcast(packet []byte, port int) error {
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	sent := false
	var lastErr error
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			lastErr = err
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: broadcastAddr(n), Port: port})
			if err == nil {
				_, err = conn.Write(packet)
				conn.Close()
			}
			if err != nil {
				lastErr = err
			} else {
				sent = true
			}
		}
	}
	if !sent {
		return errors.Join(errors.New("no network to send on"), lastErr)
	}
	return nil
}

func broadcastAddr(n *net.IPNet) net.IP {
	ip := n.IP.To4()
	mask := n.Mask[len(n.Mask)-4:]
	out := make(net.IP, 4)
	for i := range out {
		out[i] = ip[i] | ^mask[i]
	}
	return out
}

// While the computer sleeps, the page gets the model list from last time, so that
// a message can be sent, which wakes it.

func modelListFile() string {
	return filepath.Join(util.EnvOr("DATA_DIR", "./data"), "models.json")
}

func saveModelList(body []byte) {
	if old, err := os.ReadFile(modelListFile()); err == nil && string(old) == string(body) {
		return
	}
	// Two pages may save at once, so each writes its own file first.
	f, err := os.CreateTemp(filepath.Dir(modelListFile()), "models-*.tmp")
	if err != nil {
		log.Printf("/api/models: save list: %v", err)
		return
	}
	_, err = f.Write(body)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), modelListFile())
	}
	if err != nil {
		os.Remove(f.Name())
		log.Printf("/api/models: save list: %v", err)
	}
}

// savedModelList returns the last list with every model cold: after a sleep they
// usually have to be loaded again.
func savedModelList() ([]byte, bool) {
	raw, err := os.ReadFile(modelListFile())
	if err != nil {
		return nil, false
	}
	var list map[string]any
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	models, _ := list["data"].([]any)
	if len(models) == 0 {
		return nil, false
	}
	for _, m := range models {
		if m, ok := m.(map[string]any); ok && m["state"] != nil {
			m["state"] = "cold"
		}
	}
	body, err := json.Marshal(list)
	return body, err == nil
}
