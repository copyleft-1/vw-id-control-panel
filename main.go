package main

import (
	"bytes"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 构建版本：编译时用 -ldflags "-X main.buildVersion=2026.12.14" 注入
var buildVersion = "dev"

//go:embed car.png
var carPNG []byte

//go:embed car-photo.jpg
var carPhotoJPG []byte

//go:embed car-photo-wide-s.jpg
var carPhotoWide []byte

//go:embed page.html
var pageHTML []byte

//go:embed manifest.webmanifest
var manifestJSON []byte

//go:embed sw.js
var swJS []byte

//go:embed icon-192.png
var icon192 []byte

//go:embed icon-512.png
var icon512 []byte

//go:embed apple-touch-icon.png
var icon180 []byte

//go:embed certs/srv.crt
var srvCRT []byte

//go:embed certs/srv.key
var srvKEY []byte

//go:embed certs/ca.crt
var caCRT []byte

const (
	cmBase = "http://[fd53:7cb8:383:3::106]:29738/ChargingManagementCore"
)

type Function struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Check  string `json:"check"`
	On     string `json:"on"`
	Off    string `json:"off"`
	Pause  string `json:"pause"`
	Resume string `json:"resume"`
	Note   string `json:"note"`
}

var (
	funcs []Function
	mu    sync.Mutex
)

func loadFuncs(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &funcs)
}

func runShell(cmd string) (string, error) {
	c := exec.Command("/bin/sh", "-c", cmd)
	var out bytes.Buffer
	c.Stdout = &out
	c.Stderr = &out
	err := c.Run()
	return strings.TrimSpace(out.String()), err
}

func stateHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(stateJSON())
}

type stateItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	On       bool   `json:"on"`
	Pausable bool   `json:"pausable"`
	Note     string `json:"note"`
}

func stateJSON() []byte {
	list := make([]stateItem, 0, len(funcs))
	for _, f := range funcs {
		mu.Lock()
		_, err := runShell(f.Check)
		mu.Unlock()
		list = append(list, stateItem{f.ID, f.Name, err == nil, f.Pause != "", f.Note})
	}
	b, _ := json.Marshal(list)
	return b
}

func toggleHandler(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	action := r.URL.Query().Get("action")
	var f *Function
	for i := range funcs {
		if funcs[i].ID == id {
			f = &funcs[i]
			break
		}
	}
	if f == nil {
		http.Error(w, "unknown id", http.StatusBadRequest)
		return
	}
	cmd := f.Off
	switch action {
	case "on":
		cmd = f.On
	case "resume":
		if f.Resume != "" {
			cmd = f.Resume
		} else {
			cmd = f.On
		}
	case "pause":
		// 临时暂停：只停服务，不动开机自启，下次上电自动恢复
		if f.Pause == "" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "out": "该功能不支持临时暂停"})
			return
		}
		cmd = f.Pause
	}
	mu.Lock()
	out, err := runShell(cmd)
	mu.Unlock()
	resp := map[string]interface{}{"ok": err == nil, "out": out}
	if err != nil {
		resp["err"] = err.Error()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(resp)
}

var httpClient = &http.Client{Timeout: 3 * time.Second}

type viItem struct {
	CurrentValue *float64 `json:"currentValue"`
	Type         string   `json:"type"`
	UnitPower    string   `json:"unitPower"`
}
type viResp struct {
	Data []viItem `json:"data"`
}
type piItem struct {
	CurrentChargeState string `json:"currentChargeState"`
}
type piResp struct {
	Data []piItem `json:"data"`
}
type plugItem struct {
	PlugConnectionState string `json:"plugConnectionState"`
	PlugType            string `json:"plugType"`
}
type plugResp struct {
	Data []plugItem `json:"data"`
}

func getJSON(url string, v interface{}) error {
	r, err := httpClient.Get(url)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

func chargingHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(chargingData())
}

func chargingData() map[string]interface{} {
	out := map[string]interface{}{
		"soc":     nil,
		"power":   nil,
		"unit":    "kW",
		"state":   "",
		"plugged": false,
		"ac":      "disconnected",
		"dc":      "disconnected",
		"ok":      true,
	}
	var vi viResp
	if err := getJSON(cmBase+"/valueIndications/", &vi); err != nil {
		out["ok"] = false
		out["err"] = "valueIndications: " + err.Error()
	} else {
		for _, it := range vi.Data {
			if it.CurrentValue == nil {
				continue
			}
			switch it.Type {
			case "chargingProcessInformationChargePower":
				out["power"] = *it.CurrentValue
				if it.UnitPower != "" {
					out["unit"] = it.UnitPower
				}
			case "chargingProcessInformationCurrentSoc":
				out["soc"] = *it.CurrentValue
			}
		}
	}
	var pi piResp
	if err := getJSON(cmBase+"/chargingProcessInformation", &pi); err == nil && len(pi.Data) > 0 {
		out["state"] = pi.Data[0].CurrentChargeState
	}
	var pl plugResp
	if err := getJSON(cmBase+"/chargingPlugs/", &pl); err == nil {
		for _, p := range pl.Data {
			if p.PlugConnectionState == "connected" {
				out["plugged"] = true
			}
			switch p.PlugType {
			case "GbtAc":
				out["ac"] = p.PlugConnectionState
			case "GbtDc":
				out["dc"] = p.PlugConnectionState
			}
		}
	}
	return out
}

const minLimitFile = "/data/speed-warn/minlimit"

const brightCfg = "http://[fd53:7cb8:383:3::73]:49520/smartlight/configurations/bf271827-c55b-56c0-a9f8-956d338169fc"

const scanMsPath = "/lge/app_rw/borderfix/scan.ms"

// 白框修复 agent 的扫描周期：读/写 scan.ms，agent 按 mtime 变化自行热重调。
func scanMsHandler(w http.ResponseWriter, r *http.Request) {
	val := 0
	read := func() int {
		b, err := os.ReadFile(scanMsPath)
		if err != nil {
			return 0
		}
		n, e := strconv.Atoi(strings.TrimSpace(string(b)))
		if e != nil {
			return 0
		}
		return n
	}
	val = read()
	if r.Method == "POST" {
		v := strings.TrimSpace(r.URL.Query().Get("v"))
		n, err := strconv.Atoi(v)
		if err != nil || n < 30 || n > 10000 {
			http.Error(w, "bad value", http.StatusBadRequest)
			return
		}
		if err := os.WriteFile(scanMsPath, []byte(strconv.Itoa(n)+"\n"), 0644); err != nil {
			http.Error(w, "write failed", http.StatusInternalServerError)
			return
		}
		val = n
	}
	ok := val > 0
	if val == 0 {
		val = 100 // agent 默认值（scan.ms 为空时）
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]interface{}{"ms": val, "ok": ok})
}

func brightnessHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		v := strings.TrimSpace(r.URL.Query().Get("v"))
		n, err := strconv.Atoi(v)
		if err != nil || n < 10 || n > 100 {
			http.Error(w, "bad value", http.StatusBadRequest)
			return
		}
		req, err := http.NewRequest("POST", brightCfg, strings.NewReader(`{"brightness":`+strconv.Itoa(n)+`}`))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if resp, e := httpClient.Do(req); e == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}
	}
	var b struct {
		Data struct {
			Brightness int `json:"brightness"`
		} `json:"data"`
	}
	val := -1
	if err := getJSON(brightCfg, &b); err == nil {
		val = b.Data.Brightness
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]int{"value": val})
}

func minLimitHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		v := strings.TrimSpace(r.URL.Query().Get("v"))
		ok := v == "0"
		if !ok {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 200 {
				ok = true
			}
		}
		if !ok {
			http.Error(w, "bad value", http.StatusBadRequest)
			return
		}
		if err := os.MkdirAll("/data/speed-warn", 0755); err == nil {
			os.WriteFile(minLimitFile, []byte(v+"\n"), 0644)
		}
	}
	v := "60"
	if b, err := os.ReadFile(minLimitFile); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			v = s
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"value": v})
}

// ---- 统一采集：每秒读一次车速/限速/充电，写成共享状态 ----
// 目的：多个插件不再各自去问同一批服务；脚本读本地文件，读不到再自己回退抓取。

const (
	speedURL = "http://[fd53:7cb8:383:3::73]:29721/DisplaySpeed/speeds/"
	navURL   = "http://[::1]:1337/navinterface/contents/"
	signURL  = "http://[::1]:49207/driverassistance/trafficSigns/"
	rangeURL = "http://[fd53:7cb8:383:3::8:10]:29718/DrivingRange/ranges"
	odoURL   = "http://[fd53:7cb8:383:3::8:10]:29722/Distance/distances"
	pwrURL   = "http://[fd53:7cb8:383:3::73]:49525/vehicledynamics/powermanagement/"
	kvPath   = "/tmp/vwhub/env"
	jsPath   = "/tmp/vwhub/state.json"
)

type spdItem struct {
	Name         string  `json:"name"`
	CurrentValue float64 `json:"currentValue"`
}
type spdResp struct {
	Data []spdItem `json:"data"`
}

type signItem struct {
	Name           string `json:"name"`
	SignContent    string `json:"signContent"`
	SignSpeedValue int    `json:"signSpeedValue"`
	IsSignObsolete bool   `json:"isSignObsolete"`
}
type signResp struct {
	Data []signItem `json:"data"`
}

type rangeItem struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	PhysicalValue *float64 `json:"physicalValue"`
	LogicalValue  *float64 `json:"logicalValue"`
}
type rangeResp struct {
	Data []rangeItem `json:"data"`
}

type distItem struct {
	DistanceName string  `json:"distanceName"`
	CurrentValue float64 `json:"currentValue"`
}
type distResp struct {
	Data []distItem `json:"data"`
}

type pmItem struct {
	PowerStates       string `json:"powerstates"`
	Batterymanagments string `json:"batterymanagments"`
}
type pmResp struct {
	Data []pmItem `json:"data"`
}

type liveState struct {
	Ts    int64 `json:"ts"`
	Speed struct {
		V  float64 `json:"v"`
		Ok bool    `json:"ok"`
		Ts int64   `json:"ts"`
	} `json:"speed"`
	Limit struct {
		V  int   `json:"v"`
		Ok bool  `json:"ok"`
		Ts int64 `json:"ts"`
	} `json:"limit"`
	Range struct {
		Km int   `json:"km"`
		Ok bool  `json:"ok"`
		Ts int64 `json:"ts"`
	} `json:"range"`
	Odo struct {
		Km int   `json:"km"`
		Ok bool  `json:"ok"`
		Ts int64 `json:"ts"`
	} `json:"odo"`
	Pwr struct {
		State string `json:"state"`
		Batt  string `json:"batt"`
		Ok    bool   `json:"ok"`
		Ts    int64  `json:"ts"`
	} `json:"pwr"`
	Charge struct {
		Soc     *float64 `json:"soc"`
		Power   *float64 `json:"power"`
		State   string   `json:"state"`
		Plugged bool     `json:"plugged"`
		AC      string   `json:"ac"`
		DC      string   `json:"dc"`
		Ok      bool     `json:"ok"`
		Ts      int64    `json:"ts"`
	} `json:"charge"`
}

var (
	liveMu sync.Mutex
	live   liveState
)

var liveClient = &http.Client{Timeout: 1500 * time.Millisecond}

var limitRe = regexp.MustCompile(`"speedLimit"\s*:\s*([0-9]+)`)

func fetchBody(url string) ([]byte, error) {
	r, err := liveClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	return io.ReadAll(r.Body)
}

func collectSpeed(ms int64) {
	var s spdResp
	if err := getJSON(speedURL, &s); err == nil {
		for _, it := range s.Data {
			if it.Name == "velocityPrimary" {
				liveMu.Lock()
				live.Speed.V, live.Speed.Ok, live.Speed.Ts = it.CurrentValue, true, ms
				liveMu.Unlock()
				return
			}
		}
	}
	liveMu.Lock()
	live.Speed.Ok = false
	liveMu.Unlock()
}

func collectLimit(ms int64) {
	// 限速来源改为交通标志识别（trafficSigns）：车头/地图数据库给出的真实限速值。
	// 旧的 navinterface 只有起终点，没有 speedLimit 字段，已废弃。
	var s signResp
	if err := getJSON(signURL, &s); err != nil {
		liveMu.Lock()
		live.Limit.Ok = false
		liveMu.Unlock()
		return
	}
	v := 0
	for _, it := range s.Data {
		if it.SignContent != "speedLimit" || it.SignSpeedValue <= 0 {
			continue
		}
		if v == 0 || (!it.IsSignObsolete && v > 0) {
			v = it.SignSpeedValue
		}
		if !it.IsSignObsolete {
			break
		}
	}
	liveMu.Lock()
	live.Limit.V, live.Limit.Ok, live.Limit.Ts = v, true, ms
	liveMu.Unlock()
}

// 续航：DrivingRange/ranges 里 type=PrimaryRange 才是仪表上显示的实际可跑里程
// （PrimaryMaxRange 是理想工况最大值，会明显偏大，不能用）
func collectRange(ms int64) {
	var s rangeResp
	if err := getJSON(rangeURL, &s); err == nil {
		pick := func(t string) *float64 {
			for _, it := range s.Data {
				if it.Type != t {
					continue
				}
				if it.PhysicalValue != nil {
					return it.PhysicalValue
				}
				if it.LogicalValue != nil {
					return it.LogicalValue
				}
			}
			return nil
		}
		for _, t := range []string{"PrimaryRange", "TotalRange", "PrimaryMaxRange"} {
			if v := pick(t); v != nil {
				liveMu.Lock()
				live.Range.Km, live.Range.Ok, live.Range.Ts = int(*v+0.5), true, ms
				liveMu.Unlock()
				return
			}
		}
	}
	liveMu.Lock()
	live.Range.Ok = false
	liveMu.Unlock()
}

// 总里程：Distance/distances 里 totalDistanceKilometer
func collectOdo(ms int64) {
	var s distResp
	if err := getJSON(odoURL, &s); err == nil {
		for _, it := range s.Data {
			if it.DistanceName == "totalDistanceKilometer" {
				liveMu.Lock()
				live.Odo.Km, live.Odo.Ok, live.Odo.Ts = int(it.CurrentValue+0.5), true, ms
				liveMu.Unlock()
				return
			}
		}
	}
	liveMu.Lock()
	live.Odo.Ok = false
	liveMu.Unlock()
}

// 电源状态 + 12V 电池管理状态
func collectPwr(ms int64) {
	var s pmResp
	if err := getJSON(pwrURL, &s); err == nil && len(s.Data) > 0 {
		liveMu.Lock()
		live.Pwr.State, live.Pwr.Batt, live.Pwr.Ok, live.Pwr.Ts = s.Data[0].PowerStates, s.Data[0].Batterymanagments, true, ms
		liveMu.Unlock()
		return
	}
	liveMu.Lock()
	live.Pwr.Ok = false
	liveMu.Unlock()
}

func collectCharge(ms int64) {
	ac, dc, st := "", "", ""
	var plugged bool
	ok := true

	var pl plugResp
	if err := getJSON(cmBase+"/chargingPlugs/", &pl); err == nil {
		for _, p := range pl.Data {
			switch p.PlugType {
			case "GbtAc":
				ac = p.PlugConnectionState
			case "GbtDc":
				dc = p.PlugConnectionState
			}
			if p.PlugConnectionState == "connected" {
				plugged = true
			}
		}
	} else {
		ok = false
	}

	var pi piResp
	if err := getJSON(cmBase+"/chargingProcessInformation", &pi); err == nil && len(pi.Data) > 0 {
		st = pi.Data[0].CurrentChargeState
	} else {
		ok = false
	}

	var soc, pw *float64
	var vi viResp
	if err := getJSON(cmBase+"/valueIndications/", &vi); err == nil {
		for _, it := range vi.Data {
			if it.CurrentValue == nil {
				continue
			}
			switch it.Type {
			case "chargingProcessInformationCurrentSoc":
				v := *it.CurrentValue
				soc = &v
			case "chargingProcessInformationChargePower":
				v := *it.CurrentValue
				pw = &v
			}
		}
	} else {
		ok = false
	}

	liveMu.Lock()
	live.Charge.Soc, live.Charge.Power = soc, pw
	live.Charge.State, live.Charge.Plugged = st, plugged
	live.Charge.AC, live.Charge.DC = ac, dc
	live.Charge.Ok, live.Charge.Ts = ok, ms
	liveMu.Unlock()
}

func safeTok(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// 原子写：先写 .tmp 再 rename，脚本 dot 进来不会读到半截文件
func writeLive() {
	liveMu.Lock()
	snapshot := live
	liveMu.Unlock()

	if err := os.MkdirAll("/tmp/vwhub", 0755); err != nil {
		return
	}

	b, err := json.Marshal(snapshot)
	if err == nil {
		tmp := jsPath + ".tmp"
		if os.WriteFile(tmp, b, 0644) == nil {
			os.Rename(tmp, jsPath)
		}
	}

	socV, pwV := "-1", "-1"
	if snapshot.Charge.Soc != nil {
		socV = strconv.FormatFloat(*snapshot.Charge.Soc, 'f', 1, 64)
	}
	if snapshot.Charge.Power != nil {
		pwV = strconv.FormatFloat(*snapshot.Charge.Power, 'f', 2, 64)
	}
	kv := fmt.Sprintf(`VW_TS=%d
VW_SPEED=%s
VW_SPEED_OK=%d
VW_SPEED_TS=%d
VW_LIMIT=%d
VW_LIMIT_OK=%d
VW_LIMIT_TS=%d
VW_CHG_SOC=%s
VW_CHG_POWER=%s
VW_CHG_STATE=%s
VW_CHG_PLUGGED=%d
VW_CHG_AC=%s
VW_CHG_DC=%s
VW_CHG_OK=%d
VW_CHG_TS=%d
`,
		snapshot.Ts,
		strconv.FormatFloat(snapshot.Speed.V, 'f', 1, 64), boolInt(snapshot.Speed.Ok), snapshot.Speed.Ts,
		snapshot.Limit.V, boolInt(snapshot.Limit.Ok), snapshot.Limit.Ts,
		socV, pwV, safeTok(snapshot.Charge.State), boolInt(snapshot.Charge.Plugged),
		safeTok(snapshot.Charge.AC), safeTok(snapshot.Charge.DC), boolInt(snapshot.Charge.Ok), snapshot.Charge.Ts,
	)
	tmp := kvPath + ".tmp"
	if os.WriteFile(tmp, []byte(kv), 0644) == nil {
		os.Rename(tmp, kvPath)
	}
}

func collectorLoop() {
	tick := 0
	for {
		ms := time.Now().UnixMilli()
		liveMu.Lock()
		live.Ts = ms
		liveMu.Unlock()

		collectSpeed(ms)
		collectLimit(ms)
		if tick%2 == 0 { // 充电数据 2 秒一次，够用且更轻
			collectCharge(ms)
		}
		if tick%3 == 0 { // 车辆信息 3 秒一次
			collectPwr(ms)
		}
		if tick%5 == 0 { // 续航/总里程 5 秒一次，变化很慢
			collectRange(ms)
			collectOdo(ms)
		}
		writeLive()

		tick++
		time.Sleep(time.Second)
	}
}

func liveHandler(w http.ResponseWriter, r *http.Request) {
	liveMu.Lock()
	snapshot := live
	liveMu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(snapshot)
}

const gnssBase = "http://[::1]:30001/gnss"

type gnssSimpleResp struct {
	Data []struct {
		Direction string `json:"direction"`
		Speed     string `json:"speed"`
		Latitude  string `json:"latitude"`
		Longitude string `json:"longitude"`
	} `json:"data"`
}

// gnssHeading 读取车辆当前航向角（0=正北，顺时针）
func gnssHeading() (int, bool) {
	var g gnssSimpleResp
	if err := getJSON(gnssBase+"/simple/", &g); err != nil || len(g.Data) == 0 {
		return 0, false
	}
	d, err := strconv.ParseFloat(g.Data[0].Direction, 64)
	if err != nil {
		return 0, false
	}
	for d < 0 {
		d += 360
	}
	return int(d+0.5) % 360, true
}

// 车辆信息：续航 / 总里程 / 车速 / 限速 / 电源 / 电池管理
func vehicleHandler(w http.ResponseWriter, r *http.Request) {
	liveMu.Lock()
	s := live
	liveMu.Unlock()

	powerTxt := map[string]string{"on": "已上电", "off": "已断电", "standby": "待机"}[s.Pwr.State]
	if powerTxt == "" {
		powerTxt = s.Pwr.State
	}
	battTxt := map[string]string{"noLimitation": "正常", "limitation": "受限", "critical": "告警"}[s.Pwr.Batt]
	if battTxt == "" {
		battTxt = s.Pwr.Batt
	}

	out := map[string]interface{}{
		"ok":       true,
		"range":    nil,
		"odo":      nil,
		"speed":    nil,
		"limit":    nil,
		"power":    nil,
		"batt":     nil,
		"heading":  nil,
		"range_ok": s.Range.Ok,
		"pwr_ok":   s.Pwr.Ok,
	}
	if h, ok := gnssHeading(); ok {
		out["heading"] = h
	}
	if s.Range.Ok {
		out["range"] = s.Range.Km
	}
	if s.Odo.Ok {
		out["odo"] = s.Odo.Km
	}
	if s.Speed.Ok {
		out["speed"] = int(s.Speed.V + 0.5)
	}
	if s.Limit.Ok && s.Limit.V > 0 {
		out["limit"] = s.Limit.V
	}
	if s.Pwr.Ok {
		out["power"] = powerTxt
		out["batt"] = battTxt
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

// ---- 车机 -> 安卓虚拟机 状态推送桥（车机主动连出去，安卓端不访问外网）----

// 车机 -> 安卓端状态推送桥；地址通过环境变量 ANDROID_BRIDGE 配置，默认本机占位
var androidBridge = func() string {
	if v := os.Getenv("ANDROID_BRIDGE"); v != "" {
		return v
	}
	return "http://127.0.0.1:8081/push"
}()

var bridgeClient = &http.Client{Timeout: 4 * time.Second}

type bridgeCmd struct {
	ID         string `json:"id"`
	Action     string `json:"action"`
	Brightness *int   `json:"brightness"`
	MinLimit   *string `json:"minlimit"`
}

func readBrightness() int {
	var b struct {
		Data struct {
			Brightness int `json:"brightness"`
		} `json:"data"`
	}
	if err := getJSON(brightCfg, &b); err == nil {
		return b.Data.Brightness
	}
	return -1
}

func readMinLimit() string {
	v := "60"
	if b, err := os.ReadFile(minLimitFile); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			v = s
		}
	}
	return v
}

func bridgeLoop() {
	for {
		time.Sleep(3 * time.Second)

		st, _ := json.Marshal(stateJSON())
		chg, _ := json.Marshal(chargingData())
		payload, _ := json.Marshal(map[string]string{
			"state":      string(st),
			"charging":   string(chg),
			"brightness": fmt.Sprintf(`{"value":%d}`, readBrightness()),
			"minlimit":   fmt.Sprintf(`{"value":%q}`, readMinLimit()),
			"stamp":      strconv.FormatInt(time.Now().Unix(), 10),
		})

		resp, err := bridgeClient.Post(androidBridge, "application/json", bytes.NewReader(payload))
		if err != nil {
			continue
		}
		var reply struct {
			Cmds []bridgeCmd `json:"cmds"`
		}
		err = json.NewDecoder(resp.Body).Decode(&reply)
		resp.Body.Close()
		if err != nil {
			continue
		}
		for _, c := range reply.Cmds {
			if c.ID != "" {
				for i := range funcs {
					if funcs[i].ID == c.ID {
						cmd := funcs[i].Off
						if c.Action == "on" {
							cmd = funcs[i].On
						}
						mu.Lock()
						runShell(cmd)
						mu.Unlock()
						break
					}
				}
			}
			if c.Brightness != nil {
				body := strings.NewReader(`{"brightness":` + strconv.Itoa(*c.Brightness) + `}`)
				if req, e := http.NewRequest("POST", brightCfg, body); e == nil {
					req.Header.Set("Content-Type", "application/json")
					if rs, e2 := httpClient.Do(req); e2 == nil {
						io.Copy(io.Discard, rs.Body)
						rs.Body.Close()
					}
				}
			}
			if c.MinLimit != nil {
				os.MkdirAll("/data/speed-warn", 0755)
				os.WriteFile(minLimitFile, []byte(*c.MinLimit+"\n"), 0644)
			}
		}
	}
}

func main() {
	conf := "/data/lamp-panel/functions.json"
	if len(os.Args) > 1 {
		conf = os.Args[1]
	}
	if err := loadFuncs(conf); err != nil {
		fmt.Fprintf(os.Stderr, "load %s: %v\n", conf, err)
		os.Exit(1)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Write(pageHTML)
	})
	mux.HandleFunc("/car.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(carPNG)
	})
	mux.HandleFunc("/car-photo.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(carPhotoJPG)
	})
	mux.HandleFunc("/car-photo-wide-s.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(carPhotoWide)
	})
	// PWA 资源
	mux.HandleFunc("/manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(manifestJSON)
	})
	mux.HandleFunc("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(swJS)
	})
	mux.HandleFunc("/icon-192.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(icon192)
	})
	mux.HandleFunc("/icon-512.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(icon512)
	})
	mux.HandleFunc("/apple-touch-icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(icon180)
	})
	// 手机一次性安装用的根证书（安卓：设置→安全→加密与凭据→安装证书→CA证书）
	mux.HandleFunc("/ca.crt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="VWHUB-CA.crt"`)
		w.Write(caCRT)
	})
	mux.HandleFunc("/api/state", stateHandler)
	mux.HandleFunc("/api/toggle", toggleHandler)
	mux.HandleFunc("/api/charging", chargingHandler)
	mux.HandleFunc("/api/minlimit", minLimitHandler)
	mux.HandleFunc("/api/brightness", brightnessHandler)
	mux.HandleFunc("/api/scanms", scanMsHandler)
	mux.HandleFunc("/api/live", liveHandler)
	mux.HandleFunc("/api/vehicle", vehicleHandler)
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "{\"version\":%q}", buildVersion)
	})
	fmt.Println("lamp-panel listening on :8080")
	// HTTPS 通道 8443：安卓 Chrome 只在安全上下文里才允许"安装应用"和 Service Worker
	go func() {
		pair, err := tls.X509KeyPair(srvCRT, srvKEY)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tls keypair: %v\n", err)
			return
		}
		srv := &http.Server{
			Addr:      ":8443",
			Handler:   mux,
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12},
		}
		fmt.Println("lamp-panel listening on :8443 (https)")
		if err := srv.ListenAndServeTLS("", ""); err != nil {
			fmt.Fprintf(os.Stderr, "https: %v\n", err)
		}
	}()
	go collectorLoop()
	// 安卓桥只在需要时开（APK 任务暂停中，默认不发无用请求）：VWHUB_BRIDGE=1 启动
	if os.Getenv("VWHUB_BRIDGE") == "1" {
		go bridgeLoop()
	}
	if err := http.ListenAndServe(":8080", mux); err != nil {
		fmt.Fprintf(os.Stderr, "server: %v\n", err)
		os.Exit(1)
	}
}