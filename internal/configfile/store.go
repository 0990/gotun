// Package configfile 管理同一目录内按名称和后缀区分的 JSON 配置。
package configfile

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"time"
)

type Store[T any] struct {
	Suffix string
	Name   func(T) string
}

func (s Store[T]) Path(dir, name string) string { return dir + "/" + name + s.Suffix }

func (s Store[T]) Exists(dir, name string) bool {
	_, err := os.Stat(s.Path(dir, name))
	return err == nil || os.IsExist(err)
}

func (s Store[T]) Delete(dir, name string) error {
	err := os.Remove(s.Path(dir, name))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s Store[T]) Load(dir string) ([]T, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var configs []T
	for _, entry := range entries {
		if entry.IsDir() || path.Ext(entry.Name()) != s.Suffix {
			continue
		}
		data, err := os.ReadFile(dir + "/" + entry.Name())
		if err != nil {
			return nil, err
		}
		var cfg T
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, err
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

func (s Store[T]) Create(dir string, cfg T) error {
	return s.write(dir, nil, cfg)
}

func (s Store[T]) Replace(dir string, old, cfg T) error {
	return s.write(dir, &old, cfg)
}

// 先在同一文件系统暂存。改名时保留旧文件，重命名失败则原路恢复。
func (s Store[T]) write(dir string, old *T, cfg T) error {
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return err
	}
	stage := filepath.Join(dir, ".staging")
	if err := os.MkdirAll(stage, os.ModePerm); err != nil {
		return err
	}
	name := s.Name(cfg)
	if old == nil && s.Exists(dir, name) {
		return fmt.Errorf("%s already exist", s.Suffix[1:])
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	// 隧道沿用无类型后缀的临时文件名。
	tag := s.Suffix
	if tag == ".tun" {
		tag = ""
	}
	f, err := os.CreateTemp(stage, name+".*"+tag+".tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}

	target := s.Path(dir, name)
	if old == nil || s.Name(*old) == name || !s.Exists(dir, s.Name(*old)) {
		return os.Rename(f.Name(), target)
	}
	oldName := s.Name(*old)
	original := s.Path(dir, oldName)
	backup := filepath.Join(stage, fmt.Sprintf("%s-%d%s.bak", oldName, time.Now().UnixNano(), tag))
	if err := os.Rename(original, backup); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), target); err != nil {
		_ = os.Rename(backup, original)
		return err
	}
	_ = os.Remove(backup)
	return nil
}
