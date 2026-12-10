package app

// 实例锁与停止控制:数据目录内的 akira.lock 标识唯一实例(实例 ID + 控制 token),
// stop 通过写 token 匹配的 akira.stop 请求优雅关停 —— 不按进程名杀、不裸信 PID。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	lockFileName = "akira.lock"
	stopFileName = "akira.stop"
)

// InstanceInfo 是实例锁内容;控制 token 只保存在数据目录,stop 必须回传匹配的 token。
type InstanceInfo struct {
	InstanceID string `json:"instance_id"`
	Token      string `json:"token"`
	PID        int    `json:"pid"`
	StartedAt  string `json:"started_at"`
	Lite       bool   `json:"lite"`
	DataDir    string `json:"data_dir"`
	DbPath     string `json:"db_path"`
}

// ErrInstanceRunning 数据目录已被其他实例持有。
var ErrInstanceRunning = errors.New("instance already running in this data dir")

// AcquireInstanceLock 以独占创建锁文件的方式获取实例锁;dbPath 记录平台库位置供 status 使用。
func AcquireInstanceLock(dataDir, dbPath string, lite bool) (*InstanceInfo, func() error, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	path := filepath.Join(dataDir, lockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return nil, nil, ErrInstanceRunning
		}
		return nil, nil, fmt.Errorf("创建实例锁失败: %w", err)
	}
	defer f.Close()

	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, nil, fmt.Errorf("生成控制 token 失败: %w", err)
	}
	info := &InstanceInfo{
		InstanceID: newID("akira"),
		Token:      hex.EncodeToString(token[:]),
		PID:        os.Getpid(),
		StartedAt:  nowUTCString(),
		Lite:       lite,
		DataDir:    dataDir,
		DbPath:     dbPath,
	}
	b, _ := json.MarshalIndent(info, "", "  ")
	if _, err := f.Write(b); err != nil {
		return nil, nil, fmt.Errorf("写实例锁失败: %w", err)
	}
	release := func() error {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("释放实例锁失败: %w", err)
		}
		return nil
	}
	return info, release, nil
}

// ReadInstanceLock 读取实例锁;不存在返回 os.ErrNotExist 包装错误。
func ReadInstanceLock(dataDir string) (*InstanceInfo, error) {
	b, err := os.ReadFile(filepath.Join(dataDir, lockFileName))
	if err != nil {
		return nil, err
	}
	var info InstanceInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, fmt.Errorf("实例锁损坏: %w", err)
	}
	return &info, nil
}

// RequestStop 向数据目录写入停止请求;必须携带目标实例的 token 才会被接受。
func RequestStop(dataDir string) error {
	info, err := ReadInstanceLock(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no running instance in %s", dataDir)
	}
	if err != nil {
		return err
	}
	req := map[string]string{"instance_id": info.InstanceID, "token": info.Token}
	b, _ := json.Marshal(req)
	if err := os.WriteFile(filepath.Join(dataDir, stopFileName), b, 0o644); err != nil {
		return fmt.Errorf("写停止请求失败: %w", err)
	}
	return nil
}

// readStopRequest 读取停止请求并校验 token/实例 ID;不匹配返回 false(请求被忽略)。
func readStopRequest(dataDir string, want *InstanceInfo) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dataDir, stopFileName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var req struct {
		InstanceID string `json:"instance_id"`
		Token      string `json:"token"`
	}
	if err := json.Unmarshal(b, &req); err != nil {
		return false, nil // 损坏请求忽略,不留垃圾数据影响判断
	}
	return req.Token == want.Token && (req.InstanceID == "" || req.InstanceID == want.InstanceID), nil
}

// clearStopRequest 删除停止请求文件(正常关停后清理)。
func clearStopRequest(dataDir string) {
	_ = os.Remove(filepath.Join(dataDir, stopFileName))
}

func nowUTCString() string {
	return time.Now().UTC().Format(time.RFC3339)
}
