// Sword will check if route file is created, if existed, Sword will modify it
// If you want to recreated the route,you should delete the file,and then use Sword generate again, or you can copy from the `stub/route/route.stub` file

// Do not modify the notes `----Route-begin----` or `----Route-end----` or `----Import----`

package route

import (
	"compress/gzip"
	"embed"
	"io/fs"
	"net/http"
	// ----Import----

	"github.com/0990/gotun/admin/controller/relay"
	routectl "github.com/0990/gotun/admin/controller/route"
	svcctl "github.com/0990/gotun/admin/controller/service"
	"github.com/0990/gotun/admin/controller/tunnel"
	"github.com/0990/gotun/server/service"
	"github.com/0990/gotun/tun"
)

type gZipWriter struct {
	gz *gzip.Writer
	http.ResponseWriter
}

func (u *gZipWriter) Write(p []byte) (int, error) {
	return u.gz.Write(p)
}

func Register(assets embed.FS, listen string, mgr *tun.Manager, svcMgr *service.Manager, authMgr *AuthManager, version string) {
	h := http.NewServeMux()
	// Static file
	h.Handle("/go_sword_public/", http.StripPrefix("/go_sword_public/",
		http.FileServer(http.FS(assets))))
	h.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if !authMgr.IsEnabled() || authMgr.IsAuthenticated(r) {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(readFile(assets, "admin/view/login.html"))
	})
	h.HandleFunc("/api/auth/challenge", authMgr.HandleChallenge)
	h.HandleFunc("/api/auth/login", authMgr.HandleLogin)
	h.HandleFunc("/api/auth/logout", authMgr.HandleLogout)
	h.HandleFunc("/api/auth/session", authMgr.HandleSession)
	// 静态文件处理器可供所有请求复用。
	fsys, _ := fs.Sub(assets, "admin/resource/dist")
	handle := http.FileServer(http.FS(fsys))
	h.HandleFunc("/", authMgr.RequirePageAuth(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")

		gz := gzip.NewWriter(w)
		defer gz.Close()
		handle.ServeHTTP(&gZipWriter{gz: gz, ResponseWriter: w}, r)
	}))
	protected := func(pattern string, handler http.HandlerFunc) {
		h.HandleFunc(pattern, authMgr.RequireAuth(handler))
	}
	// Render Vue html component
	protected("/render", renderWithAssets(assets))
	// ----Route-begin----

	protected("GET /api/link/list", tunnel.Links(mgr))
	protected("GET /api/link/history", tunnel.LinkHistory(mgr))
	protected("GET /api/link/decisions", tunnel.LinkDecisions(mgr))
	protected("POST /api/link/upstream", tunnel.RefreshUpstreamHop(mgr))
	h.HandleFunc("GET /api/link/hop", tunnel.LinkHop(mgr))
	protected("GET /api/relay", relay.Get(mgr))
	protected("PUT /api/relay", relay.Save(mgr))
	protected("GET /api/relay/local-token", relay.LocalToken(mgr))
	protected("POST /api/relay/test", relay.TestUpstream(mgr))
	// Route tag tunnel
	protected("/api/tunnel/list", tunnel.List(mgr, version))
	protected("/api/tunnel/delete", tunnel.Delete(mgr))
	protected("/api/tunnel/set_disabled", tunnel.SetDisabled(mgr))
	protected("POST /api/tunnel/set_tags", tunnel.SetTags(mgr))
	protected("/api/tunnel/create", tunnel.Create(mgr))
	protected("/api/tunnel/edit", tunnel.Edit(mgr))
	protected("/api/tunnel/import", tunnel.Import(mgr))
	protected("/api/tunnel/export", tunnel.Export(mgr))
	protected("/api/tunnel/check_server", tunnel.CheckServer(mgr))
	protected("/api/tunnel/quality", tunnel.Quality(mgr))
	protected("/api/tunnel/probe", tunnel.Probe(mgr))
	protected("/api/tunnel/probe_history", tunnel.ProbeHistory(mgr))
	protected("GET /api/tunnel/probe_overview", tunnel.ProbeOverview(mgr))
	protected("GET /api/tunnel/traffic_overview", tunnel.TrafficOverview(mgr))
	protected("GET /api/tunnel/stream", tunnel.Stream(mgr, version))
	protected("/api/tunnel/bandwidth", tunnel.Bandwidth(mgr))
	protected("/api/tunnel/mtr/stream", tunnel.MTRStream(mgr))

	protected("/api/route_input/list", routectl.List(mgr, version))
	protected("/api/route_input/create", routectl.Create(mgr))
	protected("/api/route_input/edit", routectl.Edit(mgr))
	protected("/api/route_input/delete", routectl.Delete(mgr))
	protected("/api/route_input/set_disabled", routectl.SetDisabled(mgr))
	protected("/api/route_input/switch_log", routectl.SwitchLog(mgr))
	protected("GET /api/route_input/probe_overview", routectl.ProbeOverview(mgr))
	protected("GET /api/route_input/stream", routectl.Stream(mgr, version))

	// Route tag service（内置服务实例）
	protected("/api/service/list", svcctl.List(svcMgr, version))
	protected("/api/service/create", svcctl.Create(svcMgr))
	protected("/api/service/edit", svcctl.Edit(svcMgr))
	protected("/api/service/delete", svcctl.Delete(svcMgr))
	protected("/api/service/set_disabled", svcctl.SetDisabled(svcMgr))
	// ----Route-end----

	go func() {
		err := http.ListenAndServe(listen, h)
		if err != nil {
			panic(err)
		}
	}()
}

func renderWithAssets(assets embed.FS) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		// 解析参数，映射到文件
		if err := request.ParseForm(); err != nil {
			panic(err.Error())
		}

		path := request.FormValue("path")
		if path == "" {
			panic("lose path param")
		}

		// 从view目录中寻找文件
		body := readFile(assets, "admin/view"+path+".html")
		if _, err := writer.Write(body); err != nil {
			panic(err.Error())
		}
	}
}

func readFile(assets embed.FS, path string) []byte {
	body, err := assets.ReadFile(path)
	if err != nil {
		panic(err.Error())
	}

	return body
}
