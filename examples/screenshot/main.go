// Command screenshot is a minimal example of how to use the spice library.
//
// It connects to a SPICE server (for example QEMU started with
// "-spice port=5900,disable-ticketing=on"), waits for the guest display to
// settle, saves it as a PNG file and exits.
//
// Usage:
//
//	go run ./examples/screenshot -addr 127.0.0.1:5900 -out screen.png
package main

import (
	"flag"
	"image"
	"image/draw"
	"image/png"
	"log"
	"net"
	"os"
	"sync"
	"time"

	"github.com/Shells-com/spice"
)

// tcpConnector implements spice.Connector using a plain TCP connection.
//
// The client calls SpiceConnect once per SPICE channel (main, display,
// inputs, cursor, ...). The compress flag is a hint that the connection
// carries display data and could benefit from transport-level compression;
// a plain TCP connector can ignore it. To use TLS, return a *tls.Conn here.
type tcpConnector struct {
	addr string
}

func (c *tcpConnector) SpiceConnect(compress bool) (net.Conn, error) {
	return net.Dial("tcp", c.addr)
}

// headlessDriver implements spice.Driver without any GUI. It keeps a copy of
// the guest screen and records when it last changed.
type headlessDriver struct {
	mu          sync.Mutex
	display     image.Image // live framebuffer owned by the library
	snapshot    *image.RGBA // our own copy, safe to read from other goroutines
	lastRefresh time.Time
	ready       chan struct{}
	readyOnce   sync.Once
}

// DisplayInit is called when the display surface is ready (and again when
// it is recreated, e.g. on resolution change). The image is updated in place
// by the library; DisplayRefresh is called after each update.
func (d *headlessDriver) DisplayInit(img image.Image) {
	d.mu.Lock()
	d.display = img
	d.mu.Unlock()
	d.DisplayRefresh()
	d.readyOnce.Do(func() { close(d.ready) })
}

// DisplayRefresh is called from the display channel goroutine right after it
// draws to the framebuffer, so copying here does not race with drawing.
// A GUI driver would typically schedule a repaint instead.
func (d *headlessDriver) DisplayRefresh() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.display == nil {
		return
	}
	b := d.display.Bounds()
	if d.snapshot == nil || d.snapshot.Bounds() != b {
		d.snapshot = image.NewRGBA(b)
	}
	draw.Draw(d.snapshot, b, d.display, b.Min, draw.Src)
	d.lastRefresh = time.Now()
}

// SetEventsTarget gives access to the inputs channel, used to send keyboard
// and mouse events (OnKeyDown, OnKeyUp, MousePosition, MouseDown, MouseUp).
func (d *headlessDriver) SetEventsTarget(in *spice.ChInputs) {}

// SetMainTarget gives access to the main channel (monitor configuration,
// clipboard, guest agent messages, ...).
func (d *headlessDriver) SetMainTarget(m *spice.ChMain) {}

// SetCursor is called when the guest changes the mouse cursor image.
func (d *headlessDriver) SetCursor(img image.Image, x, y uint16) {}

// Clipboard callbacks (require spice-vdagent running in the guest).
func (d *headlessDriver) ClipboardGrabbed(sel spice.SpiceClipboardSelection, types []spice.SpiceClipboardFormat) {
}

func (d *headlessDriver) ClipboardFetch(sel spice.SpiceClipboardSelection, typ spice.SpiceClipboardFormat) ([]byte, error) {
	return nil, nil
}

func (d *headlessDriver) ClipboardRelease(sel spice.SpiceClipboardSelection) {}

func main() {
	addr := flag.String("addr", "127.0.0.1:5900", "SPICE server address (host:port)")
	password := flag.String("password", "", "SPICE password, if ticketing is enabled")
	out := flag.String("out", "screen.png", "output PNG file")
	settle := flag.Duration("settle", time.Second, "wait until the screen has not changed for this long")
	timeout := flag.Duration("timeout", 30*time.Second, "give up after this long")
	flag.Parse()

	drv := &headlessDriver{ready: make(chan struct{})}

	// New connects to the server and to every channel it advertises.
	// Channels then run in background goroutines and call back into drv.
	if _, err := spice.New(&tcpConnector{addr: *addr}, drv, *password); err != nil {
		log.Fatalf("connect: %s", err)
	}

	deadline := time.After(*timeout)
	select {
	case <-drv.ready:
	case <-deadline:
		log.Fatalf("no display received within %s", *timeout)
	}

	// Wait for the screen to stop changing (initial full redraw).
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
wait:
	for {
		select {
		case <-ticker.C:
			drv.mu.Lock()
			quiet := time.Since(drv.lastRefresh) >= *settle
			drv.mu.Unlock()
			if quiet {
				break wait
			}
		case <-deadline:
			break wait
		}
	}

	drv.mu.Lock()
	img := drv.snapshot
	drv.mu.Unlock()
	if img == nil {
		log.Fatalf("display surface not available (unsupported surface format?)")
	}

	f, err := os.Create(*out)
	if err != nil {
		log.Fatalf("create %s: %s", *out, err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		log.Fatalf("encode png: %s", err)
	}
	if err := f.Close(); err != nil {
		log.Fatalf("close %s: %s", *out, err)
	}
	log.Printf("saved %dx%d screenshot to %s", img.Bounds().Dx(), img.Bounds().Dy(), *out)
}
