package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// TrapPayload 定義前端與 Go 核心交接的標準 SNMP Trap 發送劇本格式。
type TrapPayload struct {
	TargetNMS   string    `json:"target_nms"`
	TargetPort  uint16    `json:"target_port"`
	LocalBindIP string    `json:"local_bind_ip"`
	Community   string    `json:"community"`
	Version     string    `json:"version"`
	SysUptime   uint32    `json:"sys_uptime"`
	TrapOID     string    `json:"trap_oid"`
	VarBinds    []VarBind `json:"varbinds"`

	// SNMPv1 擴充選用欄位（當 version 為 "v1" 時使用）
	Enterprise   string `json:"enterprise,omitempty"`
	AgentAddr    string `json:"agent_addr,omitempty"`
	GenericTrap  int    `json:"generic_trap,omitempty"`
	SpecificTrap int    `json:"specific_trap,omitempty"`
}

// VarBind 定義單一綁定變數（Variable Binding）的描述、OID、型態與值。
type VarBind struct {
	Name  string `json:"name"`
	OID   string `json:"oid"`
	Type  string `json:"type"`
	Value any    `json:"value"`
}

// SuiteDefaults 定義多劇本套件中共用的預設發送目標與 SNMP 參數。
type SuiteDefaults struct {
	TargetNMS   string `json:"target_nms,omitempty"`
	TargetPort  uint16 `json:"target_port,omitempty"`
	LocalBindIP string `json:"local_bind_ip,omitempty"`
	Community   string `json:"community,omitempty"`
	Version     string `json:"version,omitempty"`
}

// SuiteItem 定義多劇本套件中的單一 Trap 測試項目。
type SuiteItem struct {
	Label       string      `json:"label,omitempty"`
	Enabled     *bool       `json:"enabled,omitempty"`
	Count       int         `json:"count,omitempty"`
	Concurrency int         `json:"concurrency,omitempty"`
	IntervalMs  int         `json:"interval_ms,omitempty"`
	DelayMs     int         `json:"delay_ms,omitempty"`
	Payload     TrapPayload `json:"payload"`
}

// IsEnabled 回傳此套件項目是否啟用（未指定時預設為 true）。
func (item SuiteItem) IsEnabled() bool {
	return item.Enabled == nil || *item.Enabled
}

// TrapSuite 定義多劇本測試套件（.suite.json）的標準資料結構。
type TrapSuite struct {
	Name     string         `json:"name,omitempty"`
	Mode     string         `json:"mode,omitempty"`
	Defaults *SuiteDefaults `json:"defaults,omitempty"`
	Items    []SuiteItem    `json:"items"`
}

// LoadTrapSuite 從指定檔案路徑讀取並解析多劇本測試套件（.suite.json）。
func LoadTrapSuite(filePath string) (*TrapSuite, error) {
	if strings.TrimSpace(filePath) == "" {
		return nil, errors.New("套件檔案路徑不可為空")
	}

	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("讀取套件檔案失敗（%s）：%w", filePath, err)
	}

	suite, err := ParseTrapSuite(raw)
	if err != nil {
		return nil, fmt.Errorf("解析套件檔案失敗（%s）：%w", filePath, err)
	}
	return suite, nil
}

// ParseTrapSuite 將 JSON 位元組資料解析為 TrapSuite 並驗證必要欄位。
// 使用 UseNumber 保留大整數（如 Counter64）的精確度，避免 float64 精度遺失。
func ParseTrapSuite(data []byte) (*TrapSuite, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("JSON 套件內容不可為空")
	}

	var suite TrapSuite
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&suite); err != nil {
		return nil, fmt.Errorf("JSON 套件反序列化失敗：%w", err)
	}

	if err := suite.Validate(); err != nil {
		return nil, err
	}
	return &suite, nil
}

// Validate 檢查 TrapSuite 的執行模式、預設值套用與各啟用項目的劇本格式是否正確。
func (s *TrapSuite) Validate() error {
	if s == nil {
		return errors.New("Trap 套件指標不可為 nil")
	}

	s.Name = strings.TrimSpace(s.Name)
	mode := strings.ToLower(strings.TrimSpace(s.Mode))
	if mode == "" {
		mode = "parallel"
	}
	switch mode {
	case "parallel", "sequential":
		s.Mode = mode
	default:
		return fmt.Errorf("不支援的套件執行模式：%q（目前支援 parallel、sequential）", s.Mode)
	}

	if len(s.Items) == 0 {
		return errors.New("套件至少需包含一個劇本項目")
	}

	enabledCount := 0
	for idx := range s.Items {
		item := &s.Items[idx]
		item.Label = strings.TrimSpace(item.Label)

		// 套用套件共用預設值至尚未填寫的項目欄位
		if s.Defaults != nil {
			if strings.TrimSpace(item.Payload.TargetNMS) == "" && strings.TrimSpace(s.Defaults.TargetNMS) != "" {
				item.Payload.TargetNMS = strings.TrimSpace(s.Defaults.TargetNMS)
			}
			if item.Payload.TargetPort == 0 && s.Defaults.TargetPort != 0 {
				item.Payload.TargetPort = s.Defaults.TargetPort
			}
			if strings.TrimSpace(item.Payload.LocalBindIP) == "" && strings.TrimSpace(s.Defaults.LocalBindIP) != "" {
				item.Payload.LocalBindIP = strings.TrimSpace(s.Defaults.LocalBindIP)
			}
			if strings.TrimSpace(item.Payload.Community) == "" && strings.TrimSpace(s.Defaults.Community) != "" {
				item.Payload.Community = strings.TrimSpace(s.Defaults.Community)
			}
			if strings.TrimSpace(item.Payload.Version) == "" && strings.TrimSpace(s.Defaults.Version) != "" {
				item.Payload.Version = strings.TrimSpace(s.Defaults.Version)
			}
		}

		if !item.IsEnabled() {
			continue
		}
		enabledCount++

		if item.Count < 0 {
			return fmt.Errorf("items[%d]（%s）count 不可為負數：%d", idx, item.Label, item.Count)
		}
		if item.Count == 0 {
			item.Count = 1
		}
		if item.Concurrency < 0 {
			return fmt.Errorf("items[%d]（%s）concurrency 不可為負數：%d", idx, item.Label, item.Concurrency)
		}
		if item.Concurrency == 0 {
			item.Concurrency = 1
		}
		if item.IntervalMs < 0 {
			return fmt.Errorf("items[%d]（%s）interval_ms 不可為負數：%d", idx, item.Label, item.IntervalMs)
		}
		if item.DelayMs < 0 {
			return fmt.Errorf("items[%d]（%s）delay_ms 不可為負數：%d", idx, item.Label, item.DelayMs)
		}

		if err := item.Payload.Validate(); err != nil {
			label := item.Label
			if label == "" {
				label = item.Payload.TrapOID
			}
			return fmt.Errorf("items[%d]（%s）劇本驗證失敗：%w", idx, label, err)
		}
	}

	if enabledCount == 0 {
		return errors.New("套件中至少需有一筆啟用的劇本項目")
	}
	return nil
}

// LoadTrapPayload 從指定檔案路徑讀取並解析 JSON Trap 劇本。
func LoadTrapPayload(filePath string) (*TrapPayload, error) {
	if strings.TrimSpace(filePath) == "" {
		return nil, errors.New("劇本檔案路徑不可為空")
	}

	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("讀取劇本檔案失敗（%s）：%w", filePath, err)
	}

	payload, err := ParseTrapPayload(raw)
	if err != nil {
		return nil, fmt.Errorf("解析劇本檔案失敗（%s）：%w", filePath, err)
	}
	return payload, nil
}

// ParseTrapPayload 將 JSON 位元組資料解析為 TrapPayload 並驗證必要欄位。
// 使用 UseNumber 保留大整數（如 Counter64）的精確度，避免 float64 精度遺失。
func ParseTrapPayload(data []byte) (*TrapPayload, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("JSON 劇本內容不可為空")
	}

	var payload TrapPayload
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil, fmt.Errorf("JSON 反序列化失敗：%w", err)
	}

	if err := payload.Validate(); err != nil {
		return nil, err
	}
	return &payload, nil
}

// Validate 檢查 TrapPayload 的基礎欄位與格式是否正確。
func (p *TrapPayload) Validate() error {
	if p == nil {
		return errors.New("Trap 劇本指標不可為 nil")
	}

	p.TargetNMS = strings.TrimSpace(p.TargetNMS)
	if p.TargetNMS == "" {
		return errors.New("target_nms 不可為空")
	}

	if p.TargetPort == 0 {
		p.TargetPort = 162
	}

	p.LocalBindIP = strings.TrimSpace(p.LocalBindIP)
	if p.LocalBindIP != "" {
		if ip := net.ParseIP(p.LocalBindIP); ip == nil {
			return fmt.Errorf("local_bind_ip 格式無效：%q", p.LocalBindIP)
		}
	}

	p.Community = strings.TrimSpace(p.Community)
	if p.Community == "" {
		p.Community = "public"
	}

	ver := strings.ToLower(strings.TrimSpace(p.Version))
	if ver == "" {
		ver = "v2c"
	}
	switch ver {
	case "v2c", "2c", "v1", "1":
		if ver == "2c" {
			ver = "v2c"
		}
		if ver == "1" {
			ver = "v1"
		}
		p.Version = ver
	default:
		return fmt.Errorf("不支援的 SNMP 版本：%q（目前支援 v2c、v1）", p.Version)
	}

	p.TrapOID = strings.TrimSpace(p.TrapOID)
	if p.Version == "v2c" {
		if err := ValidateOID(p.TrapOID); err != nil {
			return fmt.Errorf("trap_oid 格式無效：%w", err)
		}
	} else {
		p.Enterprise = strings.TrimSpace(p.Enterprise)
		if p.Enterprise == "" {
			p.Enterprise = p.TrapOID
		}
		if err := ValidateOID(p.Enterprise); err != nil {
			return fmt.Errorf("SNMPv1 enterprise OID 格式無效：%w", err)
		}
		p.AgentAddr = strings.TrimSpace(p.AgentAddr)
		if p.AgentAddr == "" {
			p.AgentAddr = p.LocalBindIP
		}
		if p.AgentAddr == "" {
			p.AgentAddr = "127.0.0.1"
		}
		if ip := net.ParseIP(p.AgentAddr); ip == nil || ip.To4() == nil {
			return fmt.Errorf("SNMPv1 agent_addr 必須為有效的 IPv4 位址：%q", p.AgentAddr)
		}
	}

	for idx := range p.VarBinds {
		vb := &p.VarBinds[idx]
		vb.OID = strings.TrimSpace(vb.OID)
		vb.Type = strings.TrimSpace(vb.Type)
		if err := ValidateOID(vb.OID); err != nil {
			return fmt.Errorf("varbinds[%d]（%s）OID 格式無效：%w", idx, vb.Name, err)
		}
		if vb.Type == "" {
			return fmt.Errorf("varbinds[%d]（%s）type 不可為空", idx, vb.Name)
		}
	}

	return nil
}

// ValidateOID 驗證點分十進位 OID 字串（例如 ".1.3.6.1.4.1.5833" 或 "1.3.6.1.4.1.5833"）。
func ValidateOID(oid string) error {
	trimmed := strings.TrimSpace(oid)
	if trimmed == "" {
		return errors.New("OID 不可為空")
	}
	trimmed = strings.TrimPrefix(trimmed, ".")
	if trimmed == "" {
		return errors.New("OID 不可只有前導點")
	}

	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 {
		return fmt.Errorf("OID 至少需包含兩個節點：%q", oid)
	}
	for _, part := range parts {
		if part == "" {
			return fmt.Errorf("OID 包含空白節點：%q", oid)
		}
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return fmt.Errorf("OID 節點 %q 非有效無號整數：%w", part, err)
		}
	}
	return nil
}
