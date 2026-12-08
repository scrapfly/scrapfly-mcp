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

// TestARedirectStartsAtItsFirstHop: the hop to /products came 0.25 s after the first one, on both clocks, in any handler order, a hop to /home between them or not; its response 0.25 s after it.
func TestARedirectStartsAtItsFirstHop(t *testing.T) {
	const firstHop = `{"requestId":"r1","loaderId":"l1","documentURL":"https://web-scraping.dev/",
		"request":{"url":"https://web-scraping.dev/","method":"GET","headers":{},"initialPriority":"VeryHigh",
		"referrerPolicy":"strict-origin-when-cross-origin"},"timestamp":100.25,"wallTime":1764900000.0,
		"initiator":{"type":"other"},"redirectHasExtraInfo":false,"type":"Document"}`
	const middleHop = `{"requestId":"r1","loaderId":"l1","documentURL":"https://web-scraping.dev/home",
		"request":{"url":"https://web-scraping.dev/home","method":"GET","headers":{},"initialPriority":"VeryHigh",
		"referrerPolicy":"strict-origin-when-cross-origin"},"timestamp":100.375,"wallTime":1764900000.125,
		"initiator":{"type":"other"},"redirectHasExtraInfo":false,"type":"Document"}`
	cases := []struct {
		name string
		hops []string
	}{
		{"handled in order", []string{firstHop, requestWillBeSent}},
		{"the last hop handled first", []string{requestWillBeSent, firstHop}},
		{"the middle hop handled last", []string{firstHop, requestWillBeSent, middleHop}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newCollected(t)
				firstHandledAt := time.Now()
				c.fire(t, "Network.requestWillBeSent", tc.hops[0])
				time.Sleep(250 * time.Millisecond)
				for _, hop := range tc.hops[1:] {
					c.fire(t, "Network.requestWillBeSent", hop)
				}
				c.fire(t, "Network.responseReceived", `{"requestId":"r1","loaderId":"l1","timestamp":100.75,
					"type":"Document","response":{"url":"https://web-scraping.dev/products","status":200,"statusText":"OK",
					"headers":{},"mimeType":"text/html","charset":"utf-8","connectionReused":false,"connectionId":1,
					"encodedDataLength":0,"securityState":"secure"},"hasExtraInfo":false,"frameId":"f1"}`)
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
				if r.ttfbMs != 250 {
					t.Errorf("ttfbMs = %v, want 250: the response 0.25 s after the last hop", r.ttfbMs)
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

// TestTheLargestPaintTakesTheURLOfItsLastCandidate: the page names the same candidate's element.
func TestTheLargestPaintTakesTheURLOfItsLastCandidate(t *testing.T) {
	c := newCollected(t)
	navigatedAt := time.Now()
	c.fire(t, "Network.requestWillBeSent", requestWillBeSent)
	c.fire(t, "PerformanceTimeline.timelineEventAdded", `{"event":{"frameId":"f1","type":"largest-contentful-paint",
		"name":"","time":1764900001.25,"lcpDetails":{"renderTime":1764900001.25,"loadTime":0,"size":4000,
		"url":"https://web-scraping.dev/assets/hero-small.webp"}}}`)
	c.fire(t, "PerformanceTimeline.timelineEventAdded", `{"event":{"frameId":"f1","type":"largest-contentful-paint",
		"name":"","time":1764900001.75,"lcpDetails":{"renderTime":1764900001.75,"loadTime":0,"size":9000,
		"url":"https://web-scraping.dev/assets/banner.webp"}}}`)
	page := &pageFallback{NavStart: 1764900000150,
		LCP: &fallbackLCP{TimeMs: 1600, URL: "https://web-scraping.dev/assets/banner.webp", Element: "img#banner"}}
	report := &PSIReport{}

	c.netByID.measure(report, presetConfig{}, c.timeline, c.metrics, c.frames, page, 0, navigatedAt, navigatedAt,
		navigatedAt.Add(3*time.Second))

	if report.Metrics.LCPMs == nil || *report.Metrics.LCPMs != 1500 {
		t.Errorf("LCPMs = %v, want 1500: the last candidate, from the first request", report.Metrics.LCPMs)
	}
	if report.Metrics.LCPURL != "https://web-scraping.dev/assets/banner.webp" || report.Metrics.LCPElement != "img#banner" {
		t.Errorf("LCP = %q %q, want the last candidate's URL with the page's element img#banner",
			report.Metrics.LCPURL, report.Metrics.LCPElement)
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
		wantLCP  *int
	}{
		{"a quiet window past the observation is no strict-pass TTI", []string{fcpAt1000, longTaskAt2000}, nil, 250, nil},
		{"a long task past the observation is no blocking time", []string{fcpAt1000, longTaskAt2000, longTaskAt3250}, nil, 250, nil},
		{"the page's own paints and long tasks take the same window", nil, &pageFallback{NavStart: 1764900000150,
			FCP: new(1100.0), LCP: &fallbackLCP{TimeMs: 1300, Element: "img#hero"},
			LongTask: []fallbackTask{{StartMs: 2100, DurationMs: 300}, {StartMs: 3350, DurationMs: 200}}}, 250, new(1200)},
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

				callStart, readAt := navigatedAt.Add(-5*time.Second), navigatedAt.Add(3*time.Second)

				c.netByID.measure(report, presetConfig{}, c.timeline, c.metrics, c.frames, tc.fallback, 0, navigatedAt, callStart, readAt)

				if observed := c.netByID.observedMs(callStart, readAt); observed != 3000 {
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
				if !reflect.DeepEqual(report.Metrics.LCPMs, tc.wantLCP) {
					t.Errorf("LCPMs = %v, want %v: from the navigation's first request", report.Metrics.LCPMs, tc.wantLCP)
				}
				if tc.wantLCP != nil && report.Metrics.LCPElement != tc.fallback.LCP.Element {
					t.Errorf("LCPElement = %q, want the page's %q", report.Metrics.LCPElement, tc.fallback.LCP.Element)
				}
			})
		})
	}
}

// TestWithoutARequestTheWindowRunsFromTheCallsStart: the page's FCP stays on its own time origin.
func TestWithoutARequestTheWindowRunsFromTheCallsStart(t *testing.T) {
	callStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	readAt := callStart.Add(8 * time.Second)
	page := &pageFallback{NavStart: 1764900000150, FCP: new(1100.0)}
	report := &PSIReport{}

	netRequests{}.measure(report, presetConfig{}, nil, nil, nil, page, 0, callStart, callStart, readAt)

	if observed := (netRequests{}).observedMs(callStart, readAt); observed != 8000 {
		t.Errorf("observedMs = %d, want 8000: from the call's start to the read", observed)
	}
	if report.Metrics.FCPMs == nil || *report.Metrics.FCPMs != 1100 {
		t.Errorf("FCPMs = %v, want 1100: the page's own, from its time origin", report.Metrics.FCPMs)
	}
}

// TestThePagesPaintAndLongTasksJoinOnlyTheKindsTheTimelineLacks: page entries on the epoch clock through its time origin.
func TestThePagesPaintAndLongTasksJoinOnlyTheKindsTheTimelineLacks(t *testing.T) {
	page := &pageFallback{NavStart: 1764900000000, FCP: new(1000.0),
		LCP:      &fallbackLCP{TimeMs: 1500, SizePx: 9000, URL: "https://web-scraping.dev/assets/hero.webp"},
		LongTask: []fallbackTask{{StartMs: 2000, DurationMs: 300}}}
	pageFCP := performancetimeline.TimelineEvent{Type: "paint", Name: "first-contentful-paint", Time: 1764900001}
	pageLCP := performancetimeline.TimelineEvent{Type: "largest-contentful-paint", Time: 1764900001.5,
		LcpDetails: &performancetimeline.LargestContentfulPaint{RenderTime: 1764900001.5, Size: 9000,
			URL: "https://web-scraping.dev/assets/hero.webp"}}
	pageLongTask := performancetimeline.TimelineEvent{Type: "longtask", Time: 1764900002, Duration: 300}
	cases := []struct {
		name string
		page *pageFallback
		have []performancetimeline.TimelineEvent
		want []performancetimeline.TimelineEvent
	}{
		{"no page data", nil, nil, nil},
		{"a page without a time origin", &pageFallback{FCP: page.FCP, LCP: page.LCP, LongTask: page.LongTask}, nil, nil},
		{"no kind on the timeline", page, nil, []performancetimeline.TimelineEvent{pageFCP, pageLCP, pageLongTask}},
		{"the timeline has the first contentful paint", page,
			[]performancetimeline.TimelineEvent{{Type: "paint", Name: "first-contentful-paint"}},
			[]performancetimeline.TimelineEvent{pageLCP, pageLongTask}},
		{"the timeline has a largest contentful paint", page,
			[]performancetimeline.TimelineEvent{{Type: "largest-contentful-paint", Time: 1764900001.25}},
			[]performancetimeline.TimelineEvent{pageFCP, pageLongTask}},
		{"the timeline's largest contentful paint is before the page's time origin", page,
			[]performancetimeline.TimelineEvent{{Type: "largest-contentful-paint", Time: 1764899999.5}},
			[]performancetimeline.TimelineEvent{pageFCP, pageLCP, pageLongTask}},
		{"the timeline has a long task", page, []performancetimeline.TimelineEvent{{Type: "longtask"}},
			[]performancetimeline.TimelineEvent{pageFCP, pageLCP}},
		{"the timeline has only the first paint", page, []performancetimeline.TimelineEvent{{Type: "paint", Name: "first-paint"}},
			[]performancetimeline.TimelineEvent{pageFCP, pageLCP, pageLongTask}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.page.missingEvents(tc.have); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("missingEvents = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestTheWaitLastsFiveSecondsPastTheFirstLargestPaint: polled every 200 ms, the load fires at 1.5 s and nothing is in flight.
func TestTheWaitLastsFiveSecondsPastTheFirstLargestPaint(t *testing.T) {
	cases := []struct {
		name    string
		lcpAt   time.Duration
		atLeast time.Duration
	}{
		{"no largest paint", 0, 5 * time.Second},
		{"a largest paint seen at the 1.2 s poll", 1100 * time.Millisecond, 6200 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var timeline []performancetimeline.TimelineEvent
				loadFired, domLoaded := make(chan struct{}, 1), make(chan struct{}, 1)
				if tc.lcpAt > 0 {
					time.AfterFunc(tc.lcpAt, func() {
						mu.Lock()
						timeline = append(timeline, performancetimeline.TimelineEvent{Type: "largest-contentful-paint"})
						mu.Unlock()
					})
				}
				time.AfterFunc(1500*time.Millisecond, func() { loadFired <- struct{}{} })
				start := time.Now()

				waitForQuietLoad(loadFired, domLoaded, &mu, &timeline, netRequests{}, 30000, &PSIReport{})

				if waited := time.Since(start); waited < tc.atLeast || waited >= tc.atLeast+200*time.Millisecond {
					t.Errorf("waited %v, want from %v to one 200 ms poll past it", waited, tc.atLeast)
				}
			})
		})
	}
}
