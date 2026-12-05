package configfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreReplaceRollback(t *testing.T) {
	type config struct{ Name string }
	dir := t.TempDir()
	for _, suffix := range []string{".tun", ".route", ".service"} {
		t.Run(suffix, func(t *testing.T) {
			store := Store[config]{Suffix: suffix, Name: func(c config) string { return c.Name }}
			old, next := config{"原配置"}, config{"新配置"}
			if err := store.Create(dir, old); err != nil {
				t.Fatal(err)
			}
			if err := store.Create(dir, old); err == nil {
				t.Fatal("重复创建应失败")
			}
			// 目标位置被目录占用，迫使最后一次重命名失败。
			if err := os.Mkdir(store.Path(dir, next.Name), 0700); err != nil {
				t.Fatal(err)
			}
			if err := store.Replace(dir, old, next); err == nil {
				t.Fatal("目录冲突时不应替换成功")
			}
			configs, err := store.Load(dir)
			if err != nil || len(configs) != 1 || configs[0] != old {
				t.Fatalf("回滚后应只读到原配置，得到 %v，错误 %v", configs, err)
			}
			entries, err := os.ReadDir(filepath.Join(dir, ".staging"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("暂存目录有残留 %v，错误 %v", entries, err)
			}
			if err := os.Remove(store.Path(dir, next.Name)); err != nil {
				t.Fatal(err)
			}
			if err := store.Replace(dir, old, next); err != nil {
				t.Fatal(err)
			}
			if store.Exists(dir, old.Name) || !store.Exists(dir, next.Name) {
				t.Fatal("改名后的文件不符合预期")
			}
		})
	}
}
