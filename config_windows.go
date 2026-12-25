package main

import (
	"bytes"
	"encoding/json"
	"fmt"

	"golang.org/x/sys/windows"
	"unsafe"
)

type projectEnvelope struct {
	Protected []byte `json:"dpapiV1"`
}

// projectCipher 通过当前 Windows 用户的 DPAPI 保护整个配置，覆盖命令、收藏和变量。
func projectCipher(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 || uint64(len(data)) > 1<<32-1 {
		return nil, fmt.Errorf("配置长度无效")
	}
	src := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var dst windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&src, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &dst)
	} else {
		err = windows.CryptUnprotectData(&src, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &dst)
	}
	if err != nil {
		return nil, fmt.Errorf("无法使用当前 Windows 账户处理配置：%w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(dst.Data)))
	return bytes.Clone(unsafe.Slice(dst.Data, dst.Size)), nil
}

// decodeProjects 兼容旧数组，解密失败时禁止用空项目列表覆盖原文件。
func decodeProjects(data []byte, projects *[]Project) error {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		var box projectEnvelope
		if err := json.Unmarshal(data, &box); err != nil {
			return err
		}
		raw, err := projectCipher(box.Protected, false)
		if err != nil {
			return err
		}
		data = raw
	}
	return json.Unmarshal(data, projects)
}

// persistProjects 在明确保存或同步变动时迁移旧格式，不在启动时改写原配置。
func persistProjects(path string, list []Project) error {
	if path == "" {
		return nil
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	protected, err := projectCipher(data, true)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(projectEnvelope{protected})
	if err != nil {
		return err
	}
	return atomicWrite(path, raw)
}
