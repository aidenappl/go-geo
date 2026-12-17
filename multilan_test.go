package geo_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidenappl/go-geo"
	"github.com/aidenappl/go-geo/geotest"
)

func forwardN(t *testing.T, c *geo.Client, n int) {
	t.Helper()
	for range n {
		if _, err := c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"}); err != nil {
			t.Fatal(err)
		}
	}
}

// Two healthy copies share the calls.
func TestLANBalancesAcrossCopies(t *testing.T) {
	a, b := geotest.NewServer(t), geotest.NewServer(t)
	web := geotest.NewTLSServer(t)
	c := geo.New(geotest.Key, geo.WithLANURLs(a.URL, b.URL), geo.WithBaseURL(web.URL), geo.WithHTTPClient(web.Client()))
	forwardN(t, c, 10)
	na, nb := len(a.Requests()), len(b.Requests())
	if na+nb != 10 || na < 3 || nb < 3 || len(web.Requests()) != 0 {
		t.Fatalf("a %d b %d web %d", na, nb, len(web.Requests()))
	}
}

// One copy down: the other carries every call, HTTPS is never used, and the
// down one cools down instead of being retried on each call.
func TestOneLANCopyDownDoesNotFallBackToHTTPS(t *testing.T) {
	up := geotest.NewServer(t)
	down := closedAddr(t)
	web := geotest.NewTLSServer(t)
	c := geo.New(geotest.Key, geo.WithLANURLs(down, up.URL), geo.WithBaseURL(web.URL), geo.WithHTTPClient(web.Client()))
	forwardN(t, c, 6)
	if len(up.Requests()) != 6 || len(web.Requests()) != 0 || !c.UsingLAN() {
		t.Fatalf("up %d web %d", len(up.Requests()), len(web.Requests()))
	}
	st := c.LANStatus()
	if len(st) != 2 || st[0].URL != down || st[0].Healthy || !st[1].Healthy {
		t.Fatalf("status %+v", st)
	}
}

// Every copy down: HTTPS, and UsingLAN turns false.
func TestAllLANCopiesDownFallsBackToHTTPS(t *testing.T) {
	web := geotest.NewTLSServer(t)
	c := geo.New(geotest.Key, geo.WithLANURLs(closedAddr(t), closedAddr(t)), geo.WithBaseURL(web.URL), geo.WithHTTPClient(web.Client()))
	forwardN(t, c, 2)
	if len(web.Requests()) != 2 || c.UsingLAN() {
		t.Fatalf("web %d usingLAN %v", len(web.Requests()), c.UsingLAN())
	}
}

// A slow copy gets fewer concurrent calls than a fast one (least busy).
func TestLANPrefersTheLeastBusyCopy(t *testing.T) {
	slow, fast := geotest.NewServer(t), geotest.NewServer(t)
	slow.SetDelay(150 * time.Millisecond)
	c := geo.New(geotest.Key, geo.WithLANURLs(slow.URL, fast.URL), geo.WithBaseURL(closedAddr(t)))
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 4 {
				_, _ = c.Forward(context.Background(), geo.ForwardRequest{Query: "Denver"})
			}
		})
	}
	wg.Wait()
	if ns, nf := len(slow.Requests()), len(fast.Requests()); ns+nf != 12 || ns >= nf {
		t.Fatalf("slow %d fast %d", ns, nf)
	}
}

// WithLANURL keeps working, takes a comma-separated list, and repeats add up
// without duplicates.
func TestWithLANURLForms(t *testing.T) {
	c := geo.New(geotest.Key,
		geo.WithLANURL("http://10.0.0.1:8098/, http://10.0.0.1:8099"),
		geo.WithLANURL("http://10.0.0.1:8099"), geo.WithLANURL(""))
	if s := c.String(); !strings.Contains(s, "lan: http://10.0.0.1:8098,http://10.0.0.1:8099,") {
		t.Fatal(s)
	}
	if n := len(c.LANStatus()); n != 2 {
		t.Fatalf("%d addresses", n)
	}
	if geo.New(geotest.Key).UsingLAN() {
		t.Fatal("UsingLAN without a LAN URL")
	}
}
