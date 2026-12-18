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
	cmBase      = "http://[fd53:7cb8:383:3::106]:29738/ChargingManagementCore"
	cmExtBase   = "http://[fd53:7cb8:383:3::106]:29739/ChargingManagementExtended"
	energyBase  = "http://[fd53:7cb8:383:3::73]:49531/energystorage"
	tempURL     = "http://[fd53:7cb8:383:3::73]:29723/Temperature/temperatures/"
	vehStateURL = "http://[fd53:7cb8:383:3::73]:49525/vehicledynamics/vehicleStates/"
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
	CurrentValue      *float64 `json:"currentValue"`
	Type              string   `json:"type"`
	UnitPower         string   `json:"unitPower"`
	RestrictionReason string   `json:"restrictionReason"`
}
type viResp struct {
	Data []viItem `json:"data"`
}
type piItem struct {
	CurrentChargeState string `json:"currentChargeState"`
	ActiveTargetSoc    string `json:"activeTargetSoc"`
	ChargeTimeDisplay  string `json:"chargeTimeDisplay"`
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

// 采集专用：上游服务没就绪时快速失败（800ms），单个接口卡住不拖累整轮。
var collectClient = &http.Client{Timeout: 800 * time.Millisecond}

func collectJSON(url string, v interface{}) error {
	r, err := collectClient.Get(url)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

// 缓存超过这个年龄就不再当作当前值返回
const liveMaxAgeMs = 30000

func chargingHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(chargingData())
}

// 不再在请求里现查上游：直接返回采集循环维护的 live.Charge 缓存，并带上数据年龄 age_ms。
// ok = 最近一次采集成功且数据未过期；age_ms < 0 表示还没有任何有效采集；
// 超过 30 秒的旧值直接返回 nil，不拿旧数据冒充当前值。
func chargingData() map[string]interface{} {
	liveMu.Lock()
	c := live.Charge
	liveMu.Unlock()
	age := int64(-1)
	if c.Ts > 0 {
		age = time.Now().UnixMilli() - c.Ts
	}
	unit := c.Unit
	if unit == "" {
		unit = "kW"
	}
	fresh := c.Ok && age >= 0 && age < liveMaxAgeMs
	out := map[string]interface{}{
		"soc":     nil,
		"power":   nil,
		"unit":    unit,
		"state":   "",
		"plugged": false,
		"ac":      "disconnected",
		"dc":      "disconnected",
		"energy":  nil, // 本次充电电量 kWh（仅在车机提供有效值时）
		"remain":  nil, // 预计充满剩余分钟数（车机未在充电时会标记 invalid）
		"ok":      fresh,
		"age_ms":  age,
	}
	if age < 0 || age >= liveMaxAgeMs {
		return out
	}
	if c.Soc != nil {
		out["soc"] = *c.Soc
	}
	if c.Power != nil {
		out["power"] = *c.Power
	}
	if c.Energy != nil {
		out["energy"] = *c.Energy
	}
	if c.Remain != nil {
		out["remain"] = *c.Remain
	}
	if c.State != "" {
		out["state"] = c.State
	}
	if c.AC != "" {
		out["ac"] = c.AC
	}
	if c.DC != "" {
		out["dc"] = c.DC
	}
	out["plugged"] = c.Plugged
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
		Energy  *float64 `json:"energy"`
		Remain  *float64 `json:"remain"`
		State   string   `json:"state"`
		Unit    string   `json:"unit"`
		Plugged bool     `json:"plugged"`
		AC      string   `json:"ac"`
		DC      string   `json:"dc"`
		Ok      bool     `json:"ok"`
		Ts      int64    `json:"ts"`
	} `json:"charge"`
	Gps struct {
		Ok       bool    `json:"ok"`
		Heading  int     `json:"heading"`
		Altitude float64 `json:"altitude"`
		Lat      float64 `json:"lat"`
		Lon      float64 `json:"lon"`
		Sats     int     `json:"sats"`
		Ts       int64   `json:"ts"`
	} `json:"gps"`
	Extra struct {
		OutsideTemp  *float64 `json:"outside_temp"`
		LvVolt       *float64 `json:"lv_volt"`
		LvSoc        *float64 `json:"lv_soc"`
		HvVolt       *float64 `json:"hv_volt"`
		Ignition     string   `json:"ignition"`
		KeyContact   string   `json:"key_contact"`
		ParkBrake    string   `json:"park_brake"`
		DrivingReady string   `json:"driving_ready"`
		ComfortReady string   `json:"comfort_ready"`
		Ok           bool     `json:"ok"`
		Ts           int64    `json:"ts"`
	} `json:"extra"`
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
	if err := collectJSON(speedURL, &s); err == nil {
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
	if err := collectJSON(signURL, &s); err != nil {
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
	if err := collectJSON(rangeURL, &s); err == nil {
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
	if err := collectJSON(odoURL, &s); err == nil {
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
	if err := collectJSON(pwrURL, &s); err == nil && len(s.Data) > 0 {
		liveMu.Lock()
		live.Pwr.State, live.Pwr.Batt, live.Pwr.Ok, live.Pwr.Ts = s.Data[0].PowerStates, s.Data[0].Batterymanagments, true, ms
		liveMu.Unlock()
		return
	}
	liveMu.Lock()
	live.Pwr.Ok = false
	liveMu.Unlock()
}

// 充电：三个上游接口并发查、统一 800ms 超时；全部成功才刷新缓存与时间戳，
// 任一失败只把 Ok 置 false（保留上次值和时间，由 chargingData 按 age_ms 判断是否过期）。
func collectCharge(ms int64) {
	var pl plugResp
	var pi piResp
	var vi viResp
	var wg sync.WaitGroup
	var errPl, errPi, errVi error
	wg.Add(3)
	go func() { defer wg.Done(); errPl = collectJSON(cmBase+"/chargingPlugs/", &pl) }()
	go func() { defer wg.Done(); errPi = collectJSON(cmBase+"/chargingProcessInformation", &pi) }()
	go func() { defer wg.Done(); errVi = collectJSON(cmBase+"/valueIndications/", &vi) }()
	wg.Wait()

	if errPl != nil || errPi != nil || errVi != nil || len(pi.Data) == 0 {
		liveMu.Lock()
		live.Charge.Ok = false
		liveMu.Unlock()
		return
	}

	ac, dc := "", ""
	var plugged bool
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
	st := pi.Data[0].CurrentChargeState

	var soc, pw, en, rem *float64
	unit := ""
	var remFull *float64
	for _, it := range vi.Data {
		if it.CurrentValue == nil || it.RestrictionReason != "" {
			continue
		}
		v := *it.CurrentValue
		switch it.Type {
		case "chargingProcessInformationCurrentSoc":
			soc = &v
		case "chargingProcessInformationChargePower":
			pw = &v
			unit = it.UnitPower
		case "chargingProcessInformationChargeEnergy":
			en = &v
		case "chargingProcessInformationRemainingChargeTimeComplete":
			rem = &v
		case "chargingProcessInformationRemainingChargeTimeFull":
			remFull = &v
		}
	}
	if rem == nil {
		rem = remFull
	}

	liveMu.Lock()
	live.Charge.Soc, live.Charge.Power = soc, pw
	live.Charge.Energy, live.Charge.Remain = en, rem
	live.Charge.State, live.Charge.Plugged = st, plugged
	live.Charge.AC, live.Charge.DC = ac, dc
	live.Charge.Unit = unit
	live.Charge.Ok, live.Charge.Ts = true, ms
	liveMu.Unlock()
}

// 车辆开关状态：点火 / 钥匙 / 驻车 / 可行驶
type vehStatesResp struct {
	Data []struct {
		Name        string `json:"name"`
		SwitchValue string `json:"switchValue"`
	} `json:"data"`
}

func collectVehStates(ms int64) {
	var s vehStatesResp
	ok := false
	ign, key, brake, drive, comfort := "", "", "", "", ""
	if err := collectJSON(vehStateURL, &s); err == nil && len(s.Data) > 0 {
		ok = true
		for _, it := range s.Data {
			switch it.Name {
			case "ignition":
				ign = it.SwitchValue
			case "keyContact":
				key = it.SwitchValue
			case "parkBrake":
				brake = it.SwitchValue
			case "drivingReady":
				drive = it.SwitchValue
			case "comfortReadyState":
				comfort = it.SwitchValue
			}
		}
	}
	liveMu.Lock()
	live.Extra.Ok = ok
	live.Extra.Ignition, live.Extra.KeyContact = ign, key
	live.Extra.ParkBrake, live.Extra.DrivingReady, live.Extra.ComfortReady = brake, drive, comfort
	live.Extra.Ts = ms
	liveMu.Unlock()
}

// 车外温度：Temperature/temperatures
type tempResp struct {
	Data []struct {
		CurentValue    *float64 `json:"curentValue"`
		CurrentValue   *float64 `json:"currentValue"`
		IsValueInvalid bool     `json:"isValueInvalid"`
		Type           string   `json:"type"`
	} `json:"data"`
}

func collectTemp(ms int64) {
	var s tempResp
	var picked *float64
	if err := collectJSON(tempURL, &s); err == nil {
		var alt *float64
		for _, it := range s.Data {
			if it.IsValueInvalid {
				continue
			}
			v := it.CurentValue
			if v == nil {
				v = it.CurrentValue
			}
			if v == nil {
				continue
			}
			val := *v
			switch it.Type {
			case "outsideTemperatureFilteredUserUnit":
				picked = &val
			case "outsideTemperatureFilteredCelsius":
				alt = &val
			}
		}
		if picked == nil {
			picked = alt
		}
	}
	liveMu.Lock()
	if picked != nil {
		live.Extra.OutsideTemp = picked
	}
	liveMu.Unlock()
}

// 动力电池 / 12V 电瓶：energystorage；电压为 0 时车机并未真正上报，按不可用处理
type batteryObj struct {
	Type    string `json:"type"`
	Voltage struct {
		ID string `json:"id"`
	} `json:"voltage"`
	StateOfCharge struct {
		ID string `json:"id"`
	} `json:"stateOfCharge"`
}
type batteryResp struct {
	Data []batteryObj `json:"data"`
}
type energyVIResp struct {
	Data []struct {
		ID                string   `json:"id"`
		Name              string   `json:"name"`
		CurrentValue      *float64 `json:"currentValue"`
		RestrictionReason string   `json:"restrictionReason"`
	} `json:"data"`
}

func collectBatteries(ms int64) {
	var b batteryResp
	var vi energyVIResp
	if err := collectJSON(energyBase+"/batteries/", &b); err != nil {
		return
	}
	if err := collectJSON(energyBase+"/valueIndications/", &vi); err != nil {
		return
	}
	vals := map[string]float64{}
	for _, it := range vi.Data {
		if it.CurrentValue != nil && it.RestrictionReason == "" {
			vals[it.ID] = *it.CurrentValue
		}
	}
	var lvVolt, lvSoc, hvVolt *float64
	for _, bat := range b.Data {
		switch bat.Type {
		case "lowVoltage":
			if v, ok := vals[bat.Voltage.ID]; ok && v > 1 {
				lvVolt = &v
			}
			if v, ok := vals[bat.StateOfCharge.ID]; ok && v > 0 {
				lvSoc = &v
			}
		case "highVoltage":
			if v, ok := vals[bat.Voltage.ID]; ok && v > 50 {
				hvVolt = &v
			}
		}
	}
	liveMu.Lock()
	live.Extra.LvVolt, live.Extra.LvSoc, live.Extra.HvVolt = lvVolt, lvSoc, hvVolt
	liveMu.Unlock()
}

type gnssSimpleResp struct {
	Data []struct {
		Direction    string `json:"direction"`
		Speed        string `json:"speed"`
		Latitude     string `json:"latitude"`
		Longitude    string `json:"longitude"`
		Altitude     string `json:"altitude"`
		SatelliteCnt int    `json:"satellite_cnt"`
		Status       bool   `json:"status"`
	} `json:"data"`
}

// 定位：航向 / 海拔 / 经纬度 / 卫星数
func collectGnss(ms int64) {
	var g gnssSimpleResp
	if err := collectJSON(gnssBase+"/simple/", &g); err != nil || len(g.Data) == 0 {
		liveMu.Lock()
		live.Gps.Ok = false
		liveMu.Unlock()
		return
	}
	d := g.Data[0]
	dir, _ := strconv.ParseFloat(d.Direction, 64)
	lat, _ := strconv.ParseFloat(d.Latitude, 64)
	lon, _ := strconv.ParseFloat(d.Longitude, 64)
	alt, _ := strconv.ParseFloat(d.Altitude, 64)
	for dir < 0 {
		dir += 360
	}
	liveMu.Lock()
	live.Gps.Ok = d.Status || lat != 0 || lon != 0
	live.Gps.Heading = int(dir+0.5) % 360
	live.Gps.Lat, live.Gps.Lon, live.Gps.Altitude = lat, lon, alt
	live.Gps.Sats = d.SatelliteCnt
	live.Gps.Ts = ms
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
		start := time.Now()
		ms := start.UnixMilli()
		liveMu.Lock()
		live.Ts = ms
		liveMu.Unlock()

		// 各采集项并发执行：单个上游没就绪（800ms 超时）不会卡住其它项
		var wg sync.WaitGroup
		run := func(f func(int64)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { recover() }()
				f(ms)
			}()
		}
		run(collectSpeed)
		run(collectLimit)
		if tick%2 == 0 { // 充电数据 2 秒一次，够用且更轻
			run(collectCharge)
			run(collectGnss)
		}
		if tick%3 == 0 { // 车辆信息 3 秒一次
			run(collectPwr)
			run(collectVehStates)
		}
		if tick%5 == 0 { // 续航/总里程/温度/电瓶 5 秒一次，变化很慢
			run(collectRange)
			run(collectOdo)
			run(collectTemp)
			run(collectBatteries)
		}

		// 最多等 900ms 就把已拿到的数据写进缓存，慢的项留给下一轮
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(900 * time.Millisecond):
		}
		writeLive()

		tick++
		if el := time.Since(start); el < time.Second {
			time.Sleep(time.Second - el)
		}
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

// 车辆信息：续航 / 总里程 / 车速 / 限速 / 电源 / 电池管理 / 定位 / 温度 / 车辆状态
func vehicleHandler(w http.ResponseWriter, r *http.Request) {
	liveMu.Lock()
	s := live
	liveMu.Unlock()

	powerTxt := map[string]string{
		"on": "已上电", "off": "已断电", "standby": "待机",
		"standbyRestricted": "待机（受限）", "standbyPowerSaveOne": "待机节能 1",
		"standbyPowerSaveTwo": "待机节能 2", "onDiagnosis": "诊断模式",
		"onActivePhoneCall": "通话中上电", "onSoftwareDownLoad": "软件升级",
		"digitalClusterIntegration": "数字仪表联动", "inputOutputController": "正在关机",
	}[s.Pwr.State]
	if powerTxt == "" {
		powerTxt = s.Pwr.State
	}
	battTxt := map[string]string{
		"noLimitation": "正常", "lockIntensivePowerConsumer": "限制大功率电器",
		"lockInfotainmentElectronics": "限制信息娱乐", "shutDownIndication": "即将断电",
	}[s.Pwr.Batt]
	if battTxt == "" {
		battTxt = s.Pwr.Batt
	}

	now := time.Now().UnixMilli()
	// 超过 liveMaxAgeMs 的缓存值不再当作当前值返回（ok 也要反映这一点）
	fresh := func(ts int64, ok bool) bool { return ok && ts > 0 && now-ts < liveMaxAgeMs }
	ageOf := func(ts int64) int64 {
		if ts <= 0 {
			return -1
		}
		return now - ts
	}
	maxAge := ageOf(s.Range.Ts)
	if a := ageOf(s.Odo.Ts); a > maxAge {
		maxAge = a
	}
	if a := ageOf(s.Gps.Ts); a > maxAge {
		maxAge = a
	}
	rangeOk := fresh(s.Range.Ts, s.Range.Ok)
	odoOk := fresh(s.Odo.Ts, s.Odo.Ok)
	gpsOk := fresh(s.Gps.Ts, s.Gps.Ok)
	pwrOk := fresh(s.Pwr.Ts, s.Pwr.Ok)

	out := map[string]interface{}{
		"ok":            rangeOk || odoOk || gpsOk || pwrOk,
		"age_ms":        maxAge,
		"range":         nil,
		"odo":           nil,
		"speed":         nil,
		"limit":         nil,
		"power":         nil,
		"batt":          nil,
		"heading":       nil,
		"range_ok":      rangeOk,
		"pwr_ok":        pwrOk,
		"outside_temp":  nil,
		"lv_volt":       nil,
		"lv_soc":        nil,
		"hv_volt":       nil,
		"ignition":      nil,
		"key_contact":   nil,
		"park_brake":    nil,
		"driving_ready": nil,
		"comfort_ready": nil,
	}
	if gpsOk {
		out["heading"] = s.Gps.Heading
		out["gps"] = map[string]interface{}{
			"heading":  s.Gps.Heading,
			"altitude": s.Gps.Altitude,
			"lat":      s.Gps.Lat,
			"lon":      s.Gps.Lon,
			"sats":     s.Gps.Sats,
		}
	}
	if rangeOk {
		out["range"] = s.Range.Km
	}
	if odoOk {
		out["odo"] = s.Odo.Km
	}
	if s.Speed.Ok && s.Speed.Ts > 0 && now-s.Speed.Ts < liveMaxAgeMs {
		out["speed"] = int(s.Speed.V + 0.5)
	}
	if s.Limit.Ok && s.Limit.V > 0 && s.Limit.Ts > 0 && now-s.Limit.Ts < liveMaxAgeMs {
		out["limit"] = s.Limit.V
	}
	if pwrOk {
		out["power"] = powerTxt
		out["batt"] = battTxt
	}
	if s.Extra.OutsideTemp != nil {
		out["outside_temp"] = *s.Extra.OutsideTemp
	}
	if s.Extra.LvVolt != nil {
		out["lv_volt"] = *s.Extra.LvVolt
	}
	if s.Extra.LvSoc != nil {
		out["lv_soc"] = *s.Extra.LvSoc
	}
	if s.Extra.HvVolt != nil {
		out["hv_volt"] = *s.Extra.HvVolt
	}
	if s.Extra.Ok {
		out["ignition"] = s.Extra.Ignition
		out["key_contact"] = s.Extra.KeyContact
		out["park_brake"] = s.Extra.ParkBrake
		out["driving_ready"] = s.Extra.DrivingReady
		out["comfort_ready"] = s.Extra.ComfortReady
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

// ---- 车机 -> 安卓虚拟机 状态推送桥（车机主动连出去，安卓端不访问外网）----

const androidBridge = "http://192.168.0.99:8081/push"

var bridgeClient = &http.Client{Timeout: 4 * time.Second}

type bridgeCmd struct {
	ID         string  `json:"id"`
	Action     string  `json:"action"`
	Brightness *int    `json:"brightness"`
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
