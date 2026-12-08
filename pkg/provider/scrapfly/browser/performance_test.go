package browser

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chromedp/cdproto/performance"
	"github.com/chromedp/cdproto/performancetimeline"
)

// collected is what the collectors of one session gathered.
type collected struct {
	session  *Session
	mu       sync.Mutex
	timeline []performancetimeline.TimelineEvent
	metrics  []performance.Metric
	netByID  netRequests
	frames   []screenFrame
}

func newCollected(t *testing.T) *collected {
	t.Helper()
	c := &collected{
		session: &Session{eventHandlers: map[string][]EventHandler{}},
		netByID: netRequests{},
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

// TestARedirectStartsAtItsFirstHop: the hop to /products came 0.25 s after the first one, on both clocks, its handler before or after.
func TestARedirectStartsAtItsFirstHop(t *testing.T) {
	const firstHop = `{"requestId":"r1","loaderId":"l1","documentURL":"https://web-scraping.dev/",
		"request":{"url":"https://web-scraping.dev/","method":"GET","headers":{},"initialPriority":"VeryHigh",
		"referrerPolicy":"strict-origin-when-cross-origin"},"timestamp":100.25,"wallTime":1764900000.0,
		"initiator":{"type":"other"},"redirectHasExtraInfo":false,"type":"Document"}`
	cases := []struct {
		name string
		hops []string
	}{
		{"handled in order", []string{firstHop, requestWillBeSent}},
		{"the last hop handled first", []string{requestWillBeSent, firstHop}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newCollected(t)
				firstHandledAt := time.Now()
				c.fire(t, "Network.requestWillBeSent", tc.hops[0])
				time.Sleep(250 * time.Millisecond)
				c.fire(t, "Network.requestWillBeSent", tc.hops[1])
				c.fire(t, "Network.loadingFinished", `{"requestId":"r1","timestamp":101.5,"encodedDataLength":2048}`)

				r := c.netByID["r1"]
				if r.url != "https://web-scraping.dev/products" {
					t.Errorf("url = %q, want the last hop's", r.url)
				}
				if r.startMs != 1764900000000 {
					t.Errorf("startMs = %v, want 1764900000000: the first hop's wallTime", r.startMs)
				}
				if !r.receivedAt.Equal(firstHandledAt) {
					t.Errorf("receivedAt = %v, want the first handled hop's arrival %v", r.receivedAt, firstHandledAt)
				}
				if r.endMs != 1764900001250 {
					t.Errorf("endMs = %v, want 1764900001250: 1.25 s after the first hop, on its wall clock", r.endMs)
				}
			})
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

	computeMetrics(report, presetConfig{}, c.timeline, c.metrics, c.netByID, c.frames, nil, 0, 0)

	if report.Metrics.FCPMs == nil || *report.Metrics.FCPMs != 500 {
		t.Errorf("FCPMs = %v, want 500: the paint 0.5 s after the request's wallTime", report.Metrics.FCPMs)
	}
}

const (
	fcpAt1000      = `{"event":{"frameId":"f1","type":"paint","name":"first-contentful-paint","time":1764900001.25}}`
	longTaskAt2000 = `{"event":{"frameId":"f1","type":"longtask","name":"self","time":1764900002.25,"duration":300}}`
	longTaskAt3250 = `{"event":{"frameId":"f1","type":"longtask","name":"self","time":1764900003.5,"duration":200}}`
	unloadBeacon   = `{"requestId":"b1","loaderId":"l0","documentURL":"https://web-scraping.dev/products",
		"request":{"url":"https://web-scraping.dev/api/beacon","method":"POST","headers":{},"initialPriority":"Low",
		"referrerPolicy":"strict-origin-when-cross-origin"},"timestamp":99.75,"wallTime":1764899999.5,
		"initiator":{"type":"script"},"redirectHasExtraInfo":false,"type":"Ping"}`
)

// TestTheObservationWindowStartsAtTheFirstRequestsArrival: a call started 5 s before the navigation's first request, read 3 s after it.
func TestTheObservationWindowStartsAtTheFirstRequestsArrival(t *testing.T) {
	cases := []struct {
		name     string
		timeline []string
		fallback *pageFallback
		wantTBT  int
	}{
		{"a quiet window past the observation is no strict-pass TTI", []string{fcpAt1000, longTaskAt2000}, nil, 250},
		{"a long task past the observation is no blocking time", []string{fcpAt1000, longTaskAt2000, longTaskAt3250}, nil, 250},
		{"the page's own paint and long tasks take the same window", nil, &pageFallback{NavStart: 1764900000150,
			FCP: new(1100.0), LCP: &fallbackLCP{TimeMs: 1300},
			LongTask: []fallbackTask{{StartMs: 2100, DurationMs: 300}, {StartMs: 3350, DurationMs: 200}}}, 250},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newCollected(t)
				c.fire(t, "Network.requestWillBeSent", unloadBeacon)
				time.Sleep(time.Second)
				navigatedAt := time.Now()
				c.fire(t, "Network.requestWillBeSent", requestWillBeSent)
				c.fire(t, "Network.loadingFinished", `{"requestId":"r1","timestamp":103.0,"encodedDataLength":2048}`)
				time.Sleep(2 * time.Second)
				c.fire(t, "Network.requestWillBeSent", `{"requestId":"r2","loaderId":"l1",
					"documentURL":"https://web-scraping.dev/products","request":{"url":"https://web-scraping.dev/assets/app.js",
					"method":"GET","headers":{},"initialPriority":"High","referrerPolicy":"strict-origin-when-cross-origin"},
					"timestamp":102.0,"wallTime":1764900001.75,"initiator":{"type":"parser"},"redirectHasExtraInfo":false,
					"type":"Script"}`)
				c.fire(t, "Network.loadingFinished", `{"requestId":"r2","timestamp":102.3,"encodedDataLength":512}`)
				for _, event := range tc.timeline {
					c.fire(t, "PerformanceTimeline.timelineEventAdded", event)
				}
				report := &PSIReport{}

				c.netByID.dropBefore(navigatedAt)
				observed := c.netByID.observedMs(navigatedAt.Add(-5*time.Second), navigatedAt.Add(3*time.Second))
				computeMetrics(report, presetConfig{}, c.timeline, c.metrics, c.netByID, c.frames, tc.fallback, 0, observed)
				applyFallback(report, tc.fallback)

				if observed != 3000 {
					t.Errorf("observedMs = %d, want 3000: from the first request's arrival to the read", observed)
				}
				if report.Metrics.FCPMs == nil || *report.Metrics.FCPMs != 1000 {
					t.Errorf("FCPMs = %v, want 1000: from the navigation's first request", report.Metrics.FCPMs)
				}
				if report.Metrics.TTIMs != nil {
					t.Errorf("TTIMs = %d, want none: no 5 s quiet window fits in the 3 s observed", *report.Metrics.TTIMs)
				}
				if report.Metrics.TBTMs == nil || *report.Metrics.TBTMs != tc.wantTBT {
					t.Errorf("TBTMs = %v, want %d: blocking time counted up to the 3 s observed", report.Metrics.TBTMs, tc.wantTBT)
				}
			})
		})
	}
}

// TestARunWithoutARequest: the window runs from the call's start and the page's FCP stays its own.
func TestARunWithoutARequest(t *testing.T) {
	callStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	page := &pageFallback{NavStart: 1764900000150, FCP: new(1100.0)}
	report := &PSIReport{}

	observed := (netRequests{}).observedMs(callStart, callStart.Add(8*time.Second))
	computeMetrics(report, presetConfig{}, nil, nil, netRequests{}, nil, page, 0, observed)
	applyFallback(report, page)

	if observed != 8000 {
		t.Errorf("observedMs = %d, want 8000: from the call's start to the read", observed)
	}
	if report.Metrics.FCPMs == nil || *report.Metrics.FCPMs != 1100 {
		t.Errorf("FCPMs = %v, want 1100: the page's own, from its time origin", report.Metrics.FCPMs)
	}
}

// TestThePagesPaintAndLongTasksJoinOnlyTheKindsTheTimelineLacks: page entries on the epoch clock through its time origin.
func TestThePagesPaintAndLongTasksJoinOnlyTheKindsTheTimelineLacks(t *testing.T) {
	page := &pageFallback{NavStart: 1764900000000, FCP: new(1000.0), LongTask: []fallbackTask{{StartMs: 2000, DurationMs: 300}}}
	pageFCP := performancetimeline.TimelineEvent{Type: "paint", Name: "first-contentful-paint", Time: 1764900001}
	pageLongTask := performancetimeline.TimelineEvent{Type: "longtask", Time: 1764900002, Duration: 300}
	cases := []struct {
		name string
		page *pageFallback
		have []performancetimeline.TimelineEvent
		want []performancetimeline.TimelineEvent
	}{
		{"no page data", nil, nil, nil},
		{"a page without a time origin", &pageFallback{FCP: new(1000.0), LongTask: page.LongTask}, nil, nil},
		{"neither kind on the timeline", page, nil, []performancetimeline.TimelineEvent{pageFCP, pageLongTask}},
		{"the timeline has the first contentful paint", page,
			[]performancetimeline.TimelineEvent{{Type: "paint", Name: "first-contentful-paint"}},
			[]performancetimeline.TimelineEvent{pageLongTask}},
		{"the timeline has a long task", page, []performancetimeline.TimelineEvent{{Type: "longtask"}},
			[]performancetimeline.TimelineEvent{pageFCP}},
		{"the timeline has only the first paint", page, []performancetimeline.TimelineEvent{{Type: "paint", Name: "first-paint"}},
			[]performancetimeline.TimelineEvent{pageFCP, pageLongTask}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.page.timelineEvents(tc.have); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("timelineEvents = %+v, want %+v", got, tc.want)
			}
		})
	}
}
