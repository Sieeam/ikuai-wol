// 一键 WOL 配置工具（电脑端）
// 双击运行，自动：提权(UAC) → 关闭快速启动 → 开启所有有线网卡的魔包唤醒 → 列出 MAC。
package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// PowerShell 脚本：产出 JSON（中文会被 ConvertTo-Json 转义成 \uXXXX，Go 端还原，避免编码乱码）
const psScript = `
$ErrorActionPreference = 'SilentlyContinue'

$mode = $env:WOLSETUP_MODE
if (-not $mode) { $mode = 'apply' }

$result = @{
    fastboot_disabled = $false
    adapters = @()
}

# 1) 快速启动（读当前值；apply 模式才关闭）
$hiber = (Get-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Power' -Name HiberbootEnabled -ErrorAction SilentlyContinue).HiberbootEnabled
$result.fastboot_disabled = ($hiber -eq 0)

if ($mode -eq 'apply') {
    reg add "HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Power" /v HiberbootEnabled /t REG_DWORD /d 0 /f | Out-Null
    $result.fastboot_disabled = $true
}

# 2) 枚举物理有线网卡（排除无线、虚拟网卡）
$nics = Get-NetAdapter -Physical | Where-Object { $_.PhysicalMediaType -eq '802.3' -or $_.ifType -eq 6 }
foreach ($nic in $nics) {
    $name = $nic.Name
    $mac  = $nic.MacAddress
    $note = ""
    $wol  = $true

    $advKw = $null
    $advVal = $null
    foreach ($kw in @('*WakeOnMagicPacket','WakeOnMagicPacket','*WakeOnMagic','WakeOnMagic','EnablePME','*EnablePME')) {
        $p = Get-NetAdapterAdvancedProperty -Name $name -RegistryKeyword $kw
        if ($p) {
            $advKw = $kw
            $advVal = $p.RegistryValue
            break
        }
    }

    # 读电源管理当前状态
    $pm = Get-NetAdapterPowerManagement -Name $name
    $wakeMagic = $pm.WakeOnMagicPacket
    $allowOff  = $pm.AllowComputerToTurnOffDevice

    if ($mode -eq 'apply') {
        Set-NetAdapterPowerManagement -Name $name -WakeOnMagicPacket Enabled
        Set-NetAdapterPowerManagement -Name $name -AllowComputerToTurnOffDevice Disabled
        $kwSet = $false
        foreach ($kw in @('*WakeOnMagicPacket','WakeOnMagicPacket','*WakeOnMagic','WakeOnMagic','EnablePME','*EnablePME')) {
            $p = Get-NetAdapterAdvancedProperty -Name $name -RegistryKeyword $kw
            if ($p) {
                Set-NetAdapterAdvancedProperty -Name $name -RegistryKeyword $kw -RegistryValue 1
                $kwSet = $true
                break
            }
        }
        if (-not $kwSet) {
            $note = "未找到标准魔包唤醒高级属性，可能需要安装官方网卡驱动后手动设置"
        }
    } else {
        # diagnose 模式：只读，判断是否已正确开启
        $advOn = $false
        if ($advKw) { $advOn = (($advVal -eq 1) -or ($advVal -eq '1') -or ($advVal -eq 'Enabled') -or ($advVal -eq 'Enable') -or ($advVal -eq 'On')) }
        $pmMagicOn = (($wakeMagic -eq 'Enabled') -or ($wakeMagic -eq 'Enable') -or ($wakeMagic -eq $true))
        $pmKeepOn  = (($allowOff -eq 'Disabled') -or ($allowOff -eq 'Disable') -or ($allowOff -eq $false))
        $wol = ($advOn -and $pmMagicOn -and $pmKeepOn)
        if (-not $advKw) { $note = "未找到魔包唤醒高级属性，需安装官方网卡驱动" }
        elseif (-not $advOn) { $note = "网卡高级属性魔包唤醒未开启" }
        elseif (-not $pmMagicOn) { $note = "电源管理「允许魔包唤醒」未勾选" }
        elseif (-not $pmKeepOn) { $note = "电源管理「允许计算机关闭此设备」仍勾选（关机会断网卡电）" }
    }

    $result.adapters += @{ name = $name; mac = $mac; wol_ok = $wol; note = $note }
}

$result | ConvertTo-Json -Depth 4
`

type adapter struct {
	Name  string `json:"name"`
	MAC   string `json:"mac"`
	WolOK bool   `json:"wol_ok"`
	Note  string `json:"note"`
}

type result struct {
	FastbootDisabled bool      `json:"fastboot_disabled"`
	Adapters         []adapter `json:"adapters"`
}

func isAdmin() bool {
	// 非管理员执行 net session 会返回「拒绝访问」（非 0）；管理员返回 0
	return exec.Command("net", "session").Run() == nil
}

func relaunchAsAdmin() {
	exe, _ := os.Executable()
	exePtr, _ := syscall.UTF16PtrFromString(exe)
	verb, _ := syscall.UTF16PtrFromString("runas")
	shell32 := syscall.NewLazyDLL("shell32.dll")
	ret, _, _ := shell32.NewProc("ShellExecuteW").Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(exePtr)),
		0, 0, 1, // SW_SHOWNORMAL
	)
	if ret <= 32 {
		fmt.Println("提权失败，请右键本程序选择「以管理员身份运行」")
		pause()
	}
}

// encodePS 把脚本按 UTF-16LE 编码后 base64，供 -EncodedCommand 使用（避免引号转义/中文乱码）
func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[i*2] = byte(v)
		b[i*2+1] = byte(v >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func pause() {
	fmt.Print("\n按回车键退出...")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func main() {
	// 控制台按 UTF-8 输出，保证中文不乱码
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	kernel32.NewProc("SetConsoleOutputCP").Call(65001)

	if !isAdmin() {
		relaunchAsAdmin()
		return
	}

	fmt.Println("==============================================")
	fmt.Println("  一键 WOL 配置工具（电脑端）")
	fmt.Println("==============================================")
	fmt.Println("正在执行，请稍候...")
	fmt.Println()

	mode := os.Getenv("WOLSETUP_MODE")
	if mode == "" {
		mode = "apply"
	}
	diag := mode == "diag"

	if diag {
		fmt.Println("==============================================")
		fmt.Println("  WOL 状态诊断（只读，不改任何设置）")
		fmt.Println("==============================================")
	} else {
		fmt.Println("==============================================")
		fmt.Println("  一键 WOL 配置工具（电脑端）")
		fmt.Println("==============================================")
		fmt.Println("正在执行，请稍候...")
		fmt.Println()
	}

	cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encodePS(psScript))
	cmd.Env = append(os.Environ(), "WOLSETUP_MODE="+mode)
	out, err := cmd.Output()
	if err != nil {
		fmt.Println("执行失败：", err)
		pause()
		return
	}

	var r result
	if err := json.Unmarshal(out, &r); err != nil {
		fmt.Println("解析结果失败：", err)
		fmt.Println("原始输出：", string(out))
		pause()
		return
	}

	if r.FastbootDisabled {
		fmt.Println("[1/3] 快速启动：已关闭")
	} else {
		if diag {
			fmt.Println("[1/3] 快速启动：❌ 仍开启（会导致关机=混合关机，WOL 可能失效）")
		} else {
			fmt.Println("[1/3] 快速启动：关闭失败，请手动关闭（电源选项 → 选择电源按钮的功能 → 取消「启用快速启动」）")
		}
	}

	fmt.Println()
	if len(r.Adapters) == 0 {
		fmt.Println("[2/3] 未找到有线网卡！请确认网线已插、有线网卡已启用。")
	} else {
		fmt.Printf("[2/3] 共找到 %d 块有线网卡：\n", len(r.Adapters))
		for i, a := range r.Adapters {
			fmt.Printf("\n  网卡 #%d：%s\n", i+1, a.Name)
			fmt.Printf("    MAC 地址：%s\n", a.MAC)
			if a.WolOK {
				fmt.Println("    魔包唤醒：✅ 已正确开启")
			} else {
				if diag {
					fmt.Println("    魔包唤醒：❌ 未正确开启")
				} else {
					fmt.Println("    魔包唤醒：设置失败")
				}
			}
			if a.Note != "" {
				fmt.Println("    问题：" + a.Note)
			}
		}
	}

	fmt.Println()
	if diag {
		fmt.Println("[3/3] 诊断结论：")
		fmt.Println("  ① 快速启动必须「已关闭」")
		fmt.Println("  ② 目标电脑的有线网卡魔包唤醒必须「✅ 已正确开启」")
		fmt.Println("  ③ 把「✅ 已正确开启」那块的 MAC，跟插件 Web 页里登记的 MAC 比对是否一致")
		fmt.Println("  ④ 若这里全绿但爱快后台「网络唤醒」仍开不了机，问题在 BIOS/网卡驱动，不在此工具")
	} else {
		fmt.Println("[3/3] 完成。接下来请确认：")
		fmt.Println("  1. BIOS 已开启 Wake-on-LAN（或 Power On By PCI-E），并关闭 ErP/EuP")
		fmt.Println("  2. 关机后电脑网口灯仍亮（说明网卡在通电待命）")
		fmt.Println("  3. 把上面显示的有线网卡 MAC 填进插件「设备表」")
	}

	pause()
}
