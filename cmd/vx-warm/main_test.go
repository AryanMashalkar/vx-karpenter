package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestTheIndexIsBuiltTheSameAndAnswers(t *testing.T) {
	a, b := build(50, 2, 4, nil), build(50, 2, 1, nil)
	if !slices.Equal(a.vectors, b.vectors) || len(a.postings) == 0 {
		t.Fatal("the index depends on how it was built")
	}
}

func TestItIsNotReadyUntilWarmAndThenReports(t *testing.T) {
	a := &app{started: time.Now(), born: "b"}
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		a.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		return r
	}
	if get("/ready").Code != http.StatusServiceUnavailable {
		t.Fatal("ready while cold")
	}
	a.ready.Store(&warm{ix: build(5, 1, 1, nil), seconds: 1})
	var one, two Report
	json.Unmarshal(get("/").Body.Bytes(), &one)
	json.Unmarshal(get("/").Body.Bytes(), &two)
	if get("/ready").Code != 200 || one.Born != "b" || one.Fresh == "" || one.Fresh == two.Fresh || one.Documents != 5 {
		t.Fatal(one, two)
	}
}
