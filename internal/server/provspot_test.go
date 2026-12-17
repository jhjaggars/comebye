package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/provhub"
	"github.com/jhjaggars/comebye/internal/provision"
)

const priceLine = `{"price":{"type":"t3.large","region":"us-east-1","zone":"us-east-1a","spot_usd_hour":0.0312,"spot_usd_day":0.75,"on_demand_usd_hour":0.0832},"v":1}` + "\n"

// The plan of an AWS spot request carries the price the tool read now, beside
// the catalog's estimate; a price line that is not well formed is dropped.
func TestHubPlanCarriesTheLiveSpotPrice(t *testing.T) {
	s, _, wk, hdr := hubSetup(t)
	wk.set(t, "create.events", priceLine+plannedEvents())
	rec := do(s, "POST", "/api/provision/plan", hdr, `{"spec":`+okSpec+`,"region":"us-east-1"}`)
	var a struct {
		OK      bool               `json:"ok"`
		Plan    provision.Plan     `json:"plan"`
		Cost    *provision.Cost    `json:"cost"`
		SpotNow *provision.SpotNow `json:"spot_now"`
	}
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || !a.OK || a.Cost == nil || len(a.Plan.Stages) != 9 {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body)
	}
	q := a.SpotNow
	if q == nil || q.Type != "t3.large" || q.Zone != "us-east-1a" || q.SpotUSDHour != 0.0312 || q.OnDemandUSDHour != 0.0832 || q.SpotUSDDay != 0.75 || q.Unavailable != "" {
		t.Fatalf("spot_now: %+v (%s)", q, rec.Body)
	}

	// a tool that could not read it says so, and the plan is still made
	wk.set(t, "create.events", `{"price":{"type":"t3.large","zone":"us-east-1a","unavailable":"the AWS login expired; run aws login"},"v":1}`+"\n"+plannedEvents())
	rec = do(s, "POST", "/api/provision/plan", hdr, `{"spec":`+okSpec+`,"region":"us-east-1"}`)
	a.SpotNow = nil
	json.Unmarshal(rec.Body.Bytes(), &a)
	if !a.OK || a.SpotNow == nil || a.SpotNow.SpotUSDHour != 0 || !strings.Contains(a.SpotNow.Unavailable, "login expired") {
		t.Errorf("unavailable: %s", rec.Body)
	}

	// junk, and an older tool that sends no line: "unavailable", never a made-up price
	wk.set(t, "create.events", `{"price":{"type":"t3.large; rm","spot_usd_hour":0.01},"v":1}`+"\n"+plannedEvents())
	rec = do(s, "POST", "/api/provision/plan", hdr, `{"spec":`+okSpec+`,"region":"us-east-1"}`)
	a.SpotNow = nil
	json.Unmarshal(rec.Body.Bytes(), &a)
	if a.SpotNow == nil || a.SpotNow.SpotUSDHour != 0 || a.SpotNow.Unavailable == "" || a.SpotNow.Type != "t3.large" {
		t.Errorf("junk: %s", rec.Body)
	}

	// on-demand: no spot line at all
	wk.set(t, "create.events", priceLine+plannedEvents())
	od := strings.Replace(okSpec, `"spot":true`, `"spot":false`, 1)
	rec = do(s, "POST", "/api/provision/plan", hdr, `{"spec":`+od+`,"region":"us-east-1"}`)
	if strings.Contains(rec.Body.String(), "spot_usd_hour") {
		t.Errorf("on-demand plan has a spot price: %s", rec.Body)
	}
}

// The job record says what the launch was priced at, once, as spot_now; the
// journal does not carry it as a line.
func TestHubJobRecordsTheSpotPriceOfItsLaunch(t *testing.T) {
	s, _, wk, hdr := hubSetup(t)
	wk.set(t, "create.events", priceLine+plannedEvents())
	rec := do(s, "POST", "/api/provision", hdr, `{"spec":`+okSpec+`,"region":"us-east-1","key":"spot-key-12345"}`)
	var v hubJobResp
	json.Unmarshal(rec.Body.Bytes(), &v)
	hubWait(t, s, v.ID, provhub.JobOK)
	var j struct {
		SpotNow *provision.SpotNow `json:"spot_now"`
		Items   []provision.Item   `json:"items"`
	}
	getJSON(t, s, "/api/provision/jobs/"+v.ID, userHdr, &j)
	if j.SpotNow == nil || j.SpotNow.SpotUSDHour != 0.0312 || j.SpotNow.Zone != "us-east-1a" {
		t.Fatalf("spot_now: %+v", j.SpotNow)
	}
	for _, it := range j.Items {
		if it.Kind == "price" || it.Price != nil {
			t.Errorf("the price is a journal item: %+v", it)
		}
	}
}

func TestParsePriceCleansWhatItTakes(t *testing.T) {
	if p, ok := provision.ParsePrice([]byte(priceLine)); !ok || p.SpotUSDHour != 0.0312 {
		t.Errorf("good line: %+v %v", p, ok)
	}
	for _, l := range []string{`{"v":1,"seq":1,"stage":"network","state":"planned"}`, `{"v":2,"price":{"type":"t3.large"}}`, `not json`, `{"v":1,"price":{"type":"T3 LARGE"}}`} {
		if _, ok := provision.ParsePrice([]byte(l)); ok {
			t.Errorf("accepted %s", l)
		}
	}
	p, _ := provision.ParsePrice([]byte(`{"v":1,"price":{"type":"t3.large","zone":"us-east-1a; x","spot_usd_hour":-1,"unavailable":"` + strings.Repeat("x", 400) + `"}}`))
	if p.Zone != "" || p.SpotUSDHour != 0 || len(p.Unavailable) > 200 {
		t.Errorf("not cleaned: %+v", p)
	}
}
