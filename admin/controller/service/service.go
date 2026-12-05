package service

import (
	"errors"
	"net/http"
	"sort"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/pkg/util"
	"github.com/0990/gotun/server/service"
)

// Record 内置服务实例的对外展示模型（配置 + 运行状态）
type Record struct {
	service.Config
	Status string `json:"status"`
}

// List 内置服务实例列表
func List(mgr *service.Manager, version string) func(http.ResponseWriter, *http.Request) {
	return response.ListHandler(version, func() []Record {
		services := mgr.AllService()
		records := make([]Record, 0, len(services))
		for _, v := range services {
			cfg := v.Cfg()
			cfg.CreatedAt = cfg.CreatedAt.In(util.BeijingLocation)
			records = append(records, Record{Config: cfg, Status: v.Status()})
		}
		sort.Slice(records, func(i, j int) bool { return records[i].CreatedAt.Unix() > records[j].CreatedAt.Unix() })
		return records
	})
}

func Create(mgr *service.Manager) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(cfg service.Config) error {
		if cfg.Name == "" {
			return errors.New("lose name")
		}
		if cfg.Type == "" {
			return errors.New("lose type")
		}
		return mgr.AddService(cfg, true)
	})
}

func Edit(mgr *service.Manager) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(cfg service.Config) error {
		if cfg.UUID == "" {
			return errors.New("lose uuid")
		}
		return mgr.ReplaceServiceByUUID(cfg)
	})
}

func Delete(mgr *service.Manager) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(payload struct {
		Name string `json:"name"`
	}) error {
		if payload.Name == "" {
			return errors.New("lose name")
		}
		return mgr.RemoveService(payload.Name)
	})
}

func SetDisabled(mgr *service.Manager) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(payload response.Toggle) error {
		if payload.Name == "" {
			return errors.New("lose name")
		}
		return mgr.SetServiceDisabled(payload.Name, payload.Disabled)
	})
}
