package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListHandlerPagination(t *testing.T) {
	for _, count := range []int{0, 20, 21} {
		handler := ListHandler("v1", func() []int { return make([]int, count) })
		w := httptest.NewRecorder()
		body := strings.NewReader("{}")
		req := httptest.NewRequest("POST", "/?page=2", body)
		req.Header.Set("Content-Type", "application/json")
		req.Close = true
		handler(w, req)
		if body.Len() != 0 {
			t.Fatal("短连接应读完列表请求体")
		}
		var ret struct {
			Code int
			Data struct {
				List       []int
				Version    string
				Pagination Pagination
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &ret); err != nil {
			t.Fatal(err)
		}
		want := Pagination{CurrentPage: 2, PageSize: 20, TotalNums: count, TotalPages: (count + 19) / 20}
		if ret.Code != 200 || ret.Data.Pagination != want || ret.Data.Version != "v1" || ret.Data.List == nil || len(ret.Data.List) != count {
			t.Fatalf("列表应保留全量数据与分页信息，得到 %s", w.Body.String())
		}
	}
}

func TestChangeRejectsTrailingJSON(t *testing.T) {
	called := false
	handler := Change(func(payload Toggle) error { called = true; return nil })
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"a"}{}`)))
	var ret Ret
	if err := json.Unmarshal(w.Body.Bytes(), &ret); err != nil {
		t.Fatal(err)
	}
	if called || w.Code != http.StatusOK || ret.Code != 500 || ret.Msg == "" {
		t.Fatalf("无效请求不应写入，得到 %s", w.Body.String())
	}
}
