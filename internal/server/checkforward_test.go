package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/jhjaggars/comebye/internal/fleet"
)

// Every field of checkOpts reaches a peer: each is filled by reflection (a
// field of a type not filled here fails the test), sent as checksOn sends
// it, and compared with what the peer received.
func TestEveryCheckOptReachesAPeer(t *testing.T) {
	var got url.Values
	ps := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Write([]byte(`{}`))
	}))
	defer ps.Close()
	pu, _ := url.Parse(ps.URL)
	fl := fleet.New(nil, "desk", []fleet.Peer{{Name: "kube", URLs: []*url.URL{pu}}}, fleet.Options{Logf: func(string, ...any) {}})

	var all checkOpts
	v := reflect.ValueOf(&all).Elem()
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		var val reflect.Value
		switch v.Field(i).Interface().(type) {
		case bool:
			val = reflect.ValueOf(true)
		case string:
			val = reflect.ValueOf("abc1234")
		case []string:
			val = reflect.ValueOf([]string{"abc1234"})
		default:
			t.Fatalf("checkOpts.%s has a type this test does not fill: fill it here, and send it in query() and the checks op", name)
		}
		v.Field(i).Set(val)
		var one checkOpts
		reflect.ValueOf(&one).Elem().Field(i).Set(val)
		if len(one.query()) == 0 {
			t.Errorf("checkOpts.%s is not sent by query()", name)
		}
	}
	q := all.query()
	q.Set("path", "/p")
	q.Set("branch", "b")
	q.Set("base", "main")
	if code, _, err := fl.CallHost(context.Background(), "kube", "checks", q, nil); err != nil || code != 200 {
		t.Fatalf("checks = %d %v", code, err)
	}
	for k := range q {
		if got.Get(k) != q.Get(k) {
			t.Errorf("the peer did not receive %s=%s", k, q.Get(k))
		}
	}
}
