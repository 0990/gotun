package response

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

type Ret struct {
	Code int         `json:"code"`
	Msg  string      `json:"msg"`
	Data interface{} `json:"data"`
}

type List struct {
	List       interface{} `json:"list"`
	Version    string      `json:"version"`
	Pagination Pagination  `json:"pagination"`
}

type Pagination struct {
	CurrentPage int `json:"current_page"`
	PageSize    int `json:"page_size"`
	TotalPages  int `json:"total_pages"`
	TotalNums   int `json:"total_nums"`
}

type Toggle struct {
	Name     string `json:"name"`
	Disabled bool   `json:"disabled"`
}

// Recover 保持管理接口原有约定：错误码写入 JSON，HTTP 状态不变。
func Recover(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				data, _ := json.Marshal(Ret{Code: http.StatusInternalServerError, Msg: fmt.Sprint(err)})
				w.Write(data)
			}
		}()
		h(w, r)
	}
}

func JSON(query func(*http.Request) (Ret, error)) http.HandlerFunc {
	return Recover(func(w http.ResponseWriter, r *http.Request) {
		ret, err := query(r)
		if err != nil {
			ret = Ret{Code: http.StatusInternalServerError, Msg: err.Error()}
		}
		data, err := json.Marshal(ret)
		if err != nil {
			panic(err)
		}
		if _, err = w.Write(data); err != nil {
			panic(err)
		}
	})
}

// Change 先校验完整的 JSON 请求体，再执行写操作。
func Change[T any](apply func(T) error) http.HandlerFunc {
	return JSON(func(r *http.Request) (Ret, error) {
		payload, err := Body[T](r)
		if err != nil {
			return Ret{}, err
		}
		return Ret{Code: http.StatusOK, Msg: "success"}, apply(payload)
	})
}

func Body[T any](r *http.Request) (T, error) {
	var payload T
	data, err := io.ReadAll(r.Body)
	if err == nil {
		err = json.Unmarshal(data, &payload)
	}
	return payload, err
}

// ListHandler 返回全部记录，分页信息供前端使用。
func ListHandler[T any](version string, load func() []T) http.HandlerFunc {
	return JSON(func(r *http.Request) (Ret, error) {
		if err := r.ParseForm(); err != nil {
			return Ret{}, err
		}
		// 短连接关闭时，未读的 JSON 请求体可能让 Windows 重置连接，导致客户端收不到列表。
		if r.Close && r.ContentLength > 0 && r.ContentLength <= 64<<10 {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		page, err := strconv.Atoi(cmp.Or(r.FormValue("page"), "1"))
		if err != nil {
			return Ret{}, err
		}
		records := load()
		const size = 20
		return Ret{Code: http.StatusOK, Data: List{
			List: records, Version: version,
			Pagination: Pagination{CurrentPage: page, PageSize: size, TotalNums: len(records), TotalPages: (len(records) + size - 1) / size},
		}}, nil
	})
}
