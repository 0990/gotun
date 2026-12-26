package tunnel

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/0990/gotun/admin/model"
	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/pkg/util"
	"github.com/0990/gotun/server/echo"
	"github.com/0990/gotun/server/httpproxy"
	"github.com/0990/gotun/server/socks5client"
	"github.com/0990/gotun/tun"
)

func listRecords(mgr *tun.Manager) []model.Tunnel {
	services := mgr.AllService()
	records := make([]model.Tunnel, 0, len(services))
	for _, svc := range services {
		record := Config2Model(svc.Cfg())
		record.Status = svc.Status()
		record.InTCPMux, record.OutTCPMux = tun.TCPMuxConnections(svc)
		record.QualitySummary = model.QualitySummary(svc.QualitySummary())
		record.BandwidthSummary = bandwidthSummaryToModel(svc.BandwidthSummary())
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].CreatedAt != records[j].CreatedAt {
			return records[i].CreatedAt > records[j].CreatedAt
		}
		return records[i].Name < records[j].Name
	})
	return records
}

func List(mgr *tun.Manager, version string) func(http.ResponseWriter, *http.Request) {
	return response.ListHandler(version, func() []model.Tunnel {
		return listRecords(mgr)
	})
}

func withService(mgr *tun.Manager, query func(string, tun.Service) response.Ret) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		name := r.FormValue("name")
		if name == "" {
			return response.Ret{}, errors.New("lose name")
		}
		service, ok := mgr.GetService(name)
		if !ok {
			return response.Ret{}, errors.New("tun not exist")
		}
		return query(name, service), nil
	})
}

func Quality(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return withService(mgr, func(name string, service tun.Service) response.Ret {
		details := make(map[string]tun.QualitySnapshot)
		for key, snapshot := range service.QualityDetails() {
			snapshot.LastOKAt = snapshot.LastOKAt.In(util.BeijingLocation)
			details[key] = snapshot
		}

		return response.Ret{Code: http.StatusOK, Data: map[string]any{
			"name": name, "summary": service.QualitySummary(), "details": details,
		}}
	})
}

func Bandwidth(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return withService(mgr, func(name string, service tun.Service) response.Ret {
		summary, err := service.BandwidthTest()
		msg := "success"
		if err != nil {
			msg = err.Error()
		} else if summary.Status == tun.BandwidthStatusDisabled && summary.LastError != "" {
			msg = summary.LastError
		}

		return response.Ret{Code: http.StatusOK, Msg: msg, Data: map[string]any{"name": name, "summary": summary}}
	})
}

func Probe(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return response.JSON(func(*http.Request) (response.Ret, error) {
		services := mgr.AllService()
		started := 0
		for _, svc := range services {
			if svc.Probe() {
				started++
			}
		}
		skipped := len(services) - started
		return response.Ret{
			Code: http.StatusOK,
			Msg:  fmt.Sprintf("probe triggered for %d tunnel(s), skipped %d tunnel(s)", started, skipped),
			Data: map[string]int{"started": started, "skipped": skipped},
		}, nil
	})
}

func save(apply func(tun.Config) error) http.HandlerFunc {
	return response.Change(func(data model.Tunnel) error {
		cfg, err := Model2Config(&data)
		if err != nil {
			return err
		}
		return apply(*cfg)
	})
}

func Create(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return save(func(cfg tun.Config) error { return mgr.AddService(cfg, true) })
}

func Import(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return Create(mgr)
}

func Edit(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return save(mgr.ReplaceServiceByUUID)
}

func Delete(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return save(func(cfg tun.Config) error { return mgr.RemoveService(cfg.Name) })
}

func SetTags(mgr *tun.Manager) http.HandlerFunc {
	type request struct {
		Name string   `json:"name"`
		UUID string   `json:"uuid"`
		Tags []string `json:"tags"`
	}
	return response.Change(func(data request) error {
		if data.Tags == nil {
			return errors.New("请提供标签列表，清空时传入空数组")
		}
		return mgr.SetServiceTags(data.Name, data.UUID, data.Tags)
	})
}

func SetDisabled(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		payload, err := response.Body[response.Toggle](r)
		if err != nil {
			return response.Ret{}, err
		}
		if payload.Name == "" {
			return response.Ret{}, errors.New("lose name")
		}
		msg := "enabled"
		if payload.Disabled {
			msg = "disabled"
		}
		return response.Ret{Code: http.StatusOK, Msg: msg}, mgr.SetServiceDisabled(payload.Name, payload.Disabled)
	})
}

func Model2Config(ls *model.Tunnel) (*tun.Config, error) {
	return &tun.Config{
		Probe:         ls.Probe,
		UUID:          ls.UUID,
		Name:          ls.Name,
		Tags:          ls.Tags,
		Disabled:      ls.Disabled,
		Input:         ls.Input,
		Output:        ls.Output,
		Mode:          ls.Mode,
		InProtoCfg:    ls.InProtoCfg,
		InDecryptMode: ls.InDecryptMode,
		InDecryptKey:  ls.InDecryptKey,
		InExtend:      ls.InExtend,
		OutProtoCfg:   ls.OutProtoCfg,
		OutCryptMode:  ls.OutCryptMode,
		OutCryptKey:   ls.OutCryptKey,
		OutExtend:     ls.OutExtend,
	}, nil
}

func Config2Model(ls tun.Config) model.Tunnel {
	return model.Tunnel{
		Probe:         ls.Probe,
		UUID:          ls.UUID,
		Name:          ls.Name,
		Tags:          ls.Tags,
		Disabled:      ls.Disabled,
		Input:         ls.Input,
		Output:        ls.Output,
		Mode:          ls.Mode,
		InProtoCfg:    ls.InProtoCfg,
		InDecryptMode: ls.InDecryptMode,
		InDecryptKey:  ls.InDecryptKey,
		InExtend:      ls.InExtend,
		OutProtoCfg:   ls.OutProtoCfg,
		OutCryptMode:  ls.OutCryptMode,
		OutCryptKey:   ls.OutCryptKey,
		OutExtend:     ls.OutExtend,
		CreatedAt:     ParseTime2String(ls.CreatedAt),
	}
}

func bandwidthSummaryToModel(summary tun.BandwidthSummary) model.BandwidthSummary {
	return model.BandwidthSummary{
		Status:    summary.Status,
		Mbps:      summary.Mbps,
		LastError: summary.LastError,
		TestedAt:  ParseTime2String(summary.TestedAt),
	}
}

func ParseTime2String(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return util.FormatBeijingTime(t, time.RFC3339)
}

func Export(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return response.Recover(func(w http.ResponseWriter, request *http.Request) {
		name := request.FormValue("name")

		_, exist := mgr.GetService(name)
		if !exist {
			panic(errors.New("tun not exist"))
		}

		path := mgr.ServiceFile(name)

		filename := filepath.Base(path)

		file, err := os.Open(path)
		if err != nil {
			panic(err.Error())
		}
		defer file.Close()

		fileHeader := make([]byte, 512)
		file.Read(fileHeader)

		fileStat, _ := file.Stat()

		w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
		w.Header().Set("Content-Type", http.DetectContentType(fileHeader))
		w.Header().Set("Content-Length", strconv.FormatInt(fileStat.Size(), 10))

		file.Seek(0, 0)
		io.Copy(w, file)
	})
}

func CheckServer(mgr *tun.Manager) func(http.ResponseWriter, *http.Request) {
	return response.JSON(func(request *http.Request) (response.Ret, error) {
		request.ParseForm()

		serverType := request.FormValue("serverType")
		targetAddr := request.FormValue("targetAddr")

		now := time.Now()

		var result string
		switch serverType {
		case "echo":
			const req = "hello"
			for _, test := range []struct {
				network, padding string
				check            func(string, string, time.Duration) (string, error)
			}{{"tcp", " ", echo.CheckTCP}, {"udp", "", echo.CheckUDP}} {
				now := time.Now()
				reply, err := test.check(targetAddr, req, 2*time.Second)
				ms := time.Since(now).Milliseconds()
				if err != nil {
					result += fmt.Sprintf("%s failed:%s,elapse:%dms%s\n", test.network, err, ms, test.padding)
					continue
				}
				status := "passed"
				if reply != req {
					status = "failed"
				}
				result += fmt.Sprintf("%s %s,RTT:%dms,req:%s,resp:%s \n", test.network, status, ms, req, reply)
			}
		case "socks5":
			clientCfg, testWebUrl, err := socks5client.ParseUrl(targetAddr)
			if err != nil {
				result += fmt.Sprintf("parse socks5 addr failed:%s \n", err.Error())
				break
			}

			// phase 为空时同时检测 tcp+udp；否则只检测指定阶段，
			// 用于前端先展示耗时较短的 tcp 结果，再展示 udp 结果
			phase := request.FormValue("phase")

			if phase == "" || phase == "tcp" {
				response, err := socks5client.CheckTCP(clientCfg, testWebUrl, time.Second*2)
				elapseMS := time.Since(now).Milliseconds()
				if err != nil {
					result += fmt.Sprintf("tcp failed:%s,elapse:%dms \n", err.Error(), elapseMS)
				} else {
					result += fmt.Sprintf("tcp passed,elapse:%dms,%s\n", elapseMS, response)
				}
			}

			if phase == "" || phase == "udp" {
				now = time.Now()
				advertisedUDPAddr, response, err := socks5client.CheckUDP(clientCfg, time.Second*5)
				elapseMS := time.Since(now).Milliseconds()
				if err != nil {
					result += fmt.Sprintf("udp failed,elapse:%dms,\nadvertised_addr:%s,err:%s", elapseMS, advertisedUDPAddr, err.Error())
				} else {
					result += fmt.Sprintf("udp passed,elapse:%dms,\nadvertised_addr:%s,rsp(8.8.8.8):%s", elapseMS, advertisedUDPAddr, response)
				}
			}
		case "httpproxy":
			response, err := httpproxy.Check(targetAddr, time.Second*2)
			elapseMS := time.Since(now).Milliseconds()
			if err != nil {
				result += fmt.Sprintf("failed:%s,elapse:%dms", err.Error(), elapseMS)
			} else {
				result += fmt.Sprintf("passed,RTT:%dms,response(ipinfo.io):%s", elapseMS, response)
			}
		default:
			return response.Ret{}, errors.New("server type not support")
		}

		return response.Ret{Code: http.StatusOK, Msg: result}, nil
	})
}
