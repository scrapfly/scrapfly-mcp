package browser

import (
	"encoding/base64"
	"encoding/json"
	"sync"
	"testing"

	"github.com/chromedp/cdproto/performance"
	"github.com/chromedp/cdproto/performancetimeline"
)

// collected is what the collectors of one session gathered.
type collected struct {
	session  *Session
	mu       sync.Mutex
	timeline []performancetimeline.TimelineEvent
	metrics  []performance.Metric
	netByID  map[string]*netReq
	frames   []screenFrame
}

func newCollected(t *testing.T) *collected {
	t.Helper()
	c := &collected{
		session: &Session{eventHandlers: map[string][]EventHandler{}},
		netByID: map[string]*netReq{},
	}
	cleanup := registerCollectors(c.session, &c.mu, &c.timeline, &c.metrics, c.netByID, &c.frames,
		make(chan struct{}, 1), make(chan struct{}, 1))
	t.Cleanup(cleanup)
	return c
}

// fire hands one CDP event to the handlers registered for its method.
func (c *collected) fire(t *testing.T, method, params string) {
	t.Helper()
	handlers := c.session.eventHandlers[method]
	if len(handlers) == 0 {
		t.Fatalf("no collector handles %s", method)
	}
	for _, handler := range handlers {
		handler(method, json.RawMessage(params))
	}
}

const requestWillBeSent = `{"requestId":"r1","loaderId":"l1","documentURL":"https://web-scraping.dev/products",
	"request":{"url":"https://web-scraping.dev/products","method":"GET","headers":{},"initialPriority":"VeryHigh",
	"referrerPolicy":"strict-origin-when-cross-origin"},"timestamp":100.5,"wallTime":1764900000.25,
	"initiator":{"type":"other"},"redirectHasExtraInfo":false,"type":"Document"}`

func TestARequestsTimesAreMillisecondsOnTheWallClockOfItsStart(t *testing.T) {
	ends := []struct {
		name, method, params string
	}{
		{"finished", "Network.loadingFinished", `{"requestId":"r1","timestamp":101.5,"encodedDataLength":2048}`},
		{"failed", "Network.loadingFailed",
			`{"requestId":"r1","timestamp":101.5,"type":"Document","errorText":"net::ERR_FAILED","canceled":false}`},
	}
	for _, end := range ends {
		t.Run(end.name, func(t *testing.T) {
			c := newCollected(t)

			c.fire(t, "Network.requestWillBeSent", requestWillBeSent)
			c.fire(t, "Network.responseReceived", `{"requestId":"r1","loaderId":"l1","timestamp":100.75,
				"type":"Document","response":{"url":"https://web-scraping.dev/products","status":200,"statusText":"OK",
				"headers":{},"mimeType":"text/html","charset":"utf-8","connectionReused":false,"connectionId":1,
				"encodedDataLength":0,"securityState":"secure"},"hasExtraInfo":false,"frameId":"f1"}`)
			c.fire(t, end.method, end.params)

			r := c.netByID["r1"]
			if r == nil {
				t.Fatal("the request was not collected")
			}
			if r.startMs != 1764900000250 {
				t.Errorf("startMs = %v, want 1764900000250: the request's wallTime in milliseconds", r.startMs)
			}
			if r.ttfbMs != 250 {
				t.Errorf("ttfbMs = %v, want 250: the response 0.25 s after the request", r.ttfbMs)
			}
			if r.endMs != 1764900001250 {
				t.Errorf("endMs = %v, want 1764900001250: the end 1 s after the request, on its wall clock", r.endMs)
			}
		})
	}
}

func TestAScreencastFrameKeepsItsImageBytesAndItsWallTime(t *testing.T) {
	c := newCollected(t)
	image := []byte("\xff\xd8 frame bytes \xff\xd9")

	c.fire(t, "Page.screencastFrame", `{"data":"`+base64.StdEncoding.EncodeToString(image)+`","metadata":{
		"offsetTop":0,"pageScaleFactor":1,"deviceWidth":412,"deviceHeight":823,"scrollOffsetX":0,"scrollOffsetY":0,
		"timestamp":1764900000.5},"sessionId":0}`)

	if len(c.frames) != 1 {
		t.Fatalf("%d frames collected, want 1", len(c.frames))
	}
	if string(c.frames[0].data) != string(image) {
		t.Errorf("data = %q, want the decoded image %q", c.frames[0].data, image)
	}
	if c.frames[0].timestampMs != 1764900000500 {
		t.Errorf("timestampMs = %v, want 1764900000500: the frame's timestamp in milliseconds", c.frames[0].timestampMs)
	}
}

func TestFirstContentfulPaintCountsFromTheFirstRequest(t *testing.T) {
	c := newCollected(t)
	c.fire(t, "Network.requestWillBeSent", requestWillBeSent)
	c.fire(t, "PerformanceTimeline.timelineEventAdded", `{"event":{"frameId":"f1","type":"paint",
		"name":"first-contentful-paint","time":1764900000.75}}`)
	report := &PSIReport{}

	computeMetrics(report, presetConfig{}, c.timeline, c.metrics, c.netByID, c.frames, 0, 0)

	if report.Metrics.FCPMs == nil || *report.Metrics.FCPMs != 500 {
		t.Errorf("FCPMs = %v, want 500: the paint 0.5 s after the request's wallTime", report.Metrics.FCPMs)
	}
}
