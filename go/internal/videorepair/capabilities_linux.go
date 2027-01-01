//go:build linux

package videorepair

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// x/sys/unix returns the raw Linux syscall result, not libc's nice value.
func niceFromKernel(raw int) int { return 20 - raw }

func priorityResult(set, get string, setErr, getErr error, actual, want int) (string, string) {
	if setErr != nil {
		state := CapStateUnverified
		switch {
		case errors.Is(setErr, syscall.EPERM), errors.Is(setErr, syscall.EACCES):
			state = CapStateDenied
		case errors.Is(setErr, syscall.ENOSYS), errors.Is(setErr, syscall.EOPNOTSUPP):
			state = CapStateUnsupported
		}
		reason := set + ": " + errnoText(setErr)
		if getErr != nil {
			reason += "；" + get + ": " + errnoText(getErr)
		}
		return state, reason
	}
	if getErr != nil {
		return CapStateUnverified, get + ": " + errnoText(getErr)
	}
	if actual != want {
		return CapStateUnverified, get + " 读回值与请求不符"
	}
	return CapStateApplied, ""
}

func applyPriorities(hs *Handshake) {
	setErr := unix.Setpriority(unix.PRIO_PROCESS, 0, 19)
	raw, getErr := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if getErr == nil {
		hs.Nice = niceFromKernel(raw)
	} else {
		hs.Errors["nice_readback"] = errnoText(getErr)
	}
	var reason string
	hs.NiceState, reason = priorityResult("setpriority", "getpriority", setErr, getErr, hs.Nice, 19)
	if reason != "" {
		hs.Errors["nice"] = reason
	}
	setErr = ioprioSet(ioprioWhoProcess, 0, ioprioIdleValue)
	hs.IOPrio, getErr = ioprioGet(ioprioWhoProcess, 0)
	if getErr != nil {
		hs.Errors["ioprio_readback"] = errnoText(getErr)
	}
	hs.IOPrioState, reason = priorityResult("ioprio_set", "ioprio_get", setErr, getErr, hs.IOPrio, ioprioIdleValue)
	if reason != "" {
		hs.Errors["ioprio"] = reason
	}
}

func reportPriorities(c *ResourceCapabilities, hs Handshake, low, hasHS bool) {
	if !low {
		c.Priority = capOff("normal", "管理员选择 normal，不主动降权")
		c.Nice = capOff("off", "")
		c.IOPriority = capOff("off", "")
		c.Summary = "普通优先级 · 不主动降权"
		return
	}
	c.Summary = "低优先级 · 等待工具启动"
	c.Priority = CapabilityItem{Requested: "low", Observed: "待运行", State: CapStateUnverified}
	c.Nice = CapabilityItem{Requested: "19", Observed: "待运行", State: CapStateUnverified}
	c.IOPriority = CapabilityItem{Requested: "idle (class 3)", Observed: "待运行", State: CapStateUnverified}
	if !hasHS || hs.NiceState == CapStateOff {
		return
	}
	report := func(item *CapabilityItem, key, state, value string) {
		item.Observed = "未读回"
		if state == "" || hs.Errors["handshake"] != "" {
			item.Reason = "未收到有效启动器握手"
			return
		}
		item.State = state
		item.Reason = hs.Errors[key]
		if hs.Errors[key+"_readback"] == "" {
			item.Observed = value
		}
	}
	report(&c.Nice, "nice", hs.NiceState, strconv.Itoa(hs.Nice))
	report(&c.IOPriority, "ioprio", hs.IOPrioState, ioprioLabel(hs.IOPrio))
	c.Priority.Observed = "nice=" + c.Nice.Observed + " ioprio=" + c.IOPriority.Observed
	if c.IOPriority.State == CapStateApplied {
		c.IOPriority.Reason = "内核已读回；实际效果取决于设备调度器、缓存与回写"
	}
	if c.Nice.State == CapStateApplied && c.IOPriority.State == CapStateApplied {
		c.Priority.State = CapStateApplied
		c.Summary = "低优先级 · 已读回 nice 19 和 ionice idle"
	} else {
		c.Summary = "低优先级未完全确认，详见各项"
		c.Priority.Reason = c.Summary
	}
}

func reportCgroup(hs Handshake, hasHS bool) CapabilityItem {
	item := CapabilityItem{Requested: "delegated cgroup v2 leaf", Observed: "待运行", State: CapStateUnverified}
	if hs.Cgroup != "" {
		item.Observed = fmt.Sprintf("cpu.weight=%s io.weight=%s", hs.CPUWeight, hs.IOWeight)
		if hs.CPUWeight == "10" && hs.IOWeight == "default 10" {
			item.State = CapStateApplied
			item.Reason = "仅同父级竞争时的相对权重，不是硬限"
		} else {
			item.Reason = "已加入叶组，未核实 cpu.weight=10 与 io.weight=default 10"
		}
	} else if strings.TrimSpace(os.Getenv("JAVSP_REPAIR_CGROUP_DIR")) == "" {
		return capOff("off", "未委派独立修复叶组；不修改容器级 cgroup，不影响 Web")
	} else if hasHS {
		item.Observed = "未确认加入"
		item.Reason = hs.Errors["cgroup"]
		if strings.Contains(item.Reason, "EACCES") || strings.Contains(item.Reason, "EPERM") {
			item.State = CapStateDenied
		}
	}
	return item
}

func readRSSKiB(pid int) int64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "VmRSS:" && fields[2] == "kB" {
			n, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil && n > 0 {
				return n
			}
		}
	}
	return -1
}

func reportRSS(mib int, kib int64) CapabilityItem {
	item := CapabilityItem{Requested: fmt.Sprintf("%d MiB", mib), Observed: "等待工具采样", State: CapStateUnverified, Reason: "仅监控工具主进程，不是防 OOM 硬限"}
	if kib < 0 {
		item.Observed = "无法读取 VmRSS"
	}
	if kib > 0 {
		item.Observed = fmt.Sprintf("最近 RSS %.1f MiB", float64(kib)/1024)
		item.State = CapStateApplied
		if kib > int64(mib)*1024 {
			item.OverLimit = true
			item.Reason = "超过监控线；" + item.Reason
		}
	}
	return item
}
