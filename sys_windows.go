package main

import (
	"encoding/binary"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// tieChildren 让本程序启动的内核和浏览器跟着它一起结束，窗口被直接关掉时也一样。
func tieChildren() error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return err
	}
	return windows.AssignProcessToJobObject(job, windows.CurrentProcess()) // 句柄留到进程结束
}

func hiddenWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

// ownConsole 说明这个窗口是专门为本程序开的，比如双击运行。
func ownConsole() bool {
	var ids [2]uint32
	n, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&ids[0])), uintptr(len(ids)))
	return n == 1
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return err == windows.ERROR_ACCESS_DENIED
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == 259 // STILL_ACTIVE
}

type nic struct {
	Name  string
	Index int
}

// physicalNIC 找真正上网的网卡，测试流量从它直接出去，不进正在用的代理软件（TUN）。
func physicalNIC() (nic, bool) {
	size := uint32(32 << 10)
	var first *windows.IpAdapterAddresses
	for range 3 {
		buf := make([]byte, size)
		first = (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, first, &size)
		if err == nil {
			break
		}
		if first = nil; err != windows.ERROR_BUFFER_OVERFLOW {
			return nic{}, false
		}
	}
	var best nic
	bestRank := ^uint64(0)
	for a := first; a != nil; a = a.Next {
		// 有线、无线、移动宽带；TUN 类的虚拟网卡是 53
		if a.OperStatus != windows.IfOperStatusUp || a.FirstGatewayAddress == nil ||
			(a.IfType != 6 && a.IfType != 71 && a.IfType != 243 && a.IfType != 244) {
			continue
		}
		rank := uint64(a.Ipv4Metric)
		row := windows.MibIfRow2{InterfaceIndex: a.IfIndex}
		if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row) != nil || row.InterfaceAndOperStatusFlags&1 == 0 {
			rank += 1 << 32 // 不是硬件网卡，排在后面
		}
		if rank < bestRank {
			best, bestRank = nic{windows.UTF16PtrToString(a.FriendlyName), int(a.IfIndex)}, rank
		}
	}
	return best, best.Index != 0
}

// bind 让一个连接固定从这块网卡出去。
func (n nic) bind(_, _ string, c syscall.RawConn) error {
	if n.Index == 0 {
		return nil
	}
	var result error
	err := c.Control(func(fd uintptr) {
		const unicastIF = 31 // IP_UNICAST_IF 和 IPV6_UNICAST_IF
		var be [4]byte       // IPv4 的选项要网络字节序
		binary.BigEndian.PutUint32(be[:], uint32(n.Index))
		h := windows.Handle(fd)
		err4 := windows.SetsockoptInt(h, windows.IPPROTO_IP, unicastIF, int(binary.LittleEndian.Uint32(be[:])))
		err6 := windows.SetsockoptInt(h, windows.IPPROTO_IPV6, unicastIF, n.Index)
		if err4 != nil && err6 != nil { // 只支持其中一种的连接，另一个选项会报错
			result = err4
		}
	})
	if err != nil {
		return err
	}
	return result
}

func regString(root registry.Key, path, name string) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(name)
	return v
}

// 能用同一套方式控制的浏览器，都是 Chromium 内核
var browsers = map[string]string{"chrome.exe": "Google Chrome", "msedge.exe": "Microsoft Edge", "brave.exe": "Brave", "vivaldi.exe": "Vivaldi", "chromium.exe": "Chromium"}

// findBrowser 先看默认浏览器，不能用就找 Chrome、Edge 和其他的。
func findBrowser() (path, name string) {
	const choice = `Software\Microsoft\Windows\Shell\Associations\UrlAssociations\https\`
	var list []string
	for _, id := range []string{regString(registry.CURRENT_USER, choice+`UserChoiceLatest\ProgId`, "ProgId"), regString(registry.CURRENT_USER, choice+"UserChoice", "ProgId")} {
		if id != "" {
			cmd := regString(registry.CLASSES_ROOT, id+`\shell\open\command`, "")
			if m := regexp.MustCompile(`^"([^"]+)"|^(\S+)`).FindStringSubmatch(cmd); m != nil {
				list = append(list, m[1]+m[2])
			}
		}
	}
	for _, exe := range []string{"chrome.exe", "msedge.exe", "brave.exe", "vivaldi.exe"} {
		for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
			list = append(list, strings.Trim(regString(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+exe, ""), `"`))
		}
	}
	for _, p := range list {
		if name := browsers[strings.ToLower(filepath.Base(p))]; name != "" {
			if _, err := os.Stat(p); err == nil {
				return p, name
			}
		}
	}
	return "", ""
}

// systemProxy 是「设置」里的系统代理。下载订阅和内核时跟着它走。
func systemProxy(r *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(r); u != nil || err != nil {
		return u, err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil, nil
	}
	defer k.Close()
	if on, _, _ := k.GetIntegerValue("ProxyEnable"); on == 0 {
		return nil, nil
	}
	server, _, _ := k.GetStringValue("ProxyServer")
	if strings.Contains(server, "=") { // http=…;https=…
		m := regexp.MustCompile(`(?:^|;)https=([^;]+)`).FindStringSubmatch(server)
		if m == nil {
			return nil, nil
		}
		server = m[1]
	}
	if server == "" {
		return nil, nil
	}
	if !strings.Contains(server, "://") {
		server = "http://" + server
	}
	return url.Parse(server)
}

// fakeTCP 检查这台电脑能不能用伪装 TCP。能用时返回驱动文件所在的文件夹，不能用时返回原因。
// 只检测，不安装驱动。
func fakeTCP() (dir, why string) {
	image := regString(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\WinDivert`, "ImagePath")
	if image == "" {
		return "", "伪装 TCP 需要 WinDivert 驱动，这台电脑没有装"
	}
	dir = filepath.Dir(strings.TrimPrefix(image, `\??\`))
	for _, f := range []string{"WinDivert.dll", "WinDivert64.sys"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return "", "伪装 TCP 需要的 " + f + " 找不到"
		}
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return "", "伪装 TCP 需要用管理员身份运行"
	}
	return dir, ""
}
