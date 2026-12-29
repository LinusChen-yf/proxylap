// proxylap 经订阅里的每个节点请求网页、测速，给节点打分。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
)

// web 用来下载订阅和内核，跟着系统代理走。
var web = &http.Client{Transport: &http.Transport{Proxy: systemProxy, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
	DialContext: (&net.Dialer{Timeout: 15 * time.Second}).DialContext}}

const usage = `proxylap：测每个节点打开网页的速度

  proxylap                 按提示输入订阅链接，开始测试
  proxylap [选项] 订阅链接
  proxylap clean           删除下载过的内核
  proxylap version         显示版本

选项：
`

// 默认测几轮。
const defaultRounds = 10

type options struct {
	command         string // clean 或 version
	link, json      string
	rounds          int
	filters, urls   []string
	yes, all, speed bool
}

func main() {
	err := run()
	if errors.Is(err, huh.ErrUserAborted) || errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		lipgloss.Fprintln(os.Stderr, "\n"+paint(red, "出错了：")+err.Error())
	}
	if ownConsole() { // 双击打开的，程序一结束窗口就没了
		fmt.Print("\n按回车关闭窗口")
		fmt.Scanln()
	}
	if err != nil {
		os.Exit(1)
	}
}

func run() error {
	o, err := parseOptions(os.Args[1:])
	screen := term.IsTerminal(os.Stdout.Fd())
	asking := screen && term.IsTerminal(os.Stdin.Fd())
	pickColors(!asking || lipgloss.HasDarkBackground(os.Stdin, os.Stdout))
	if err != nil {
		return err
	}
	if o.command == "version" {
		printVersion()
		return nil
	}
	// Linux 的 /tmp 由所有用户共享，不能从中复用或清理内核缓存。
	if runtime.GOOS == "linux" {
		if dir, err := os.UserCacheDir(); err != nil || !filepath.IsAbs(dir) {
			return errors.New("请将 XDG_CACHE_HOME 或 HOME 设为当前用户的绝对路径")
		}
	}
	if o.command == "clean" {
		return clean()
	}
	if mihomoCore.url == "" || yamabikoCore.url == "" {
		return fmt.Errorf("暂不支持 %s/%s 的内核", runtime.GOOS, runtime.GOARCH)
	}
	if o.json != "" {
		if err := canSave(o.json); err != nil {
			return err
		}
	}
	asking = asking && !o.yes
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	defer stop()
	if err := tieChildren(); err != nil {
		return fmt.Errorf("系统不允许管理子进程：%w", err)
	}
	if o.link == "" {
		if !asking {
			return errors.New("请在命令后面写上订阅链接")
		}
		if err := o.ask(ctx); err != nil {
			return err
		}
	}
	sites, err := o.sites()
	if err != nil {
		return err
	}

	home, err := workDir()
	if err != nil {
		return err
	}
	coreCtx, stopCores := context.WithCancel(ctx)
	defer func() { // 内核全部退出后才删得掉
		stopCores()
		running.Wait()
		removeAll(home)
	}()
	sub, err := loadNodes(ctx, home, strings.TrimSpace(o.link))
	if err != nil {
		return err
	}
	b := &bench{sites: sites, rounds: o.rounds, full: o.all, nodes: pick(sub.nodes, o.filters...)}
	if err := count(b.nodes); err != nil {
		return err
	}
	if asking && !o.speed {
		if o.speed, err = confirm(ctx, "要测单线程速度吗？（会消耗较大的流量）", "", false); err != nil {
			return err
		}
	}
	if o.speed {
		b.speedURL = speedURL
	}
	if asking {
		if err := choose(ctx, b); err != nil {
			return err
		}
	}
	if err := prepareCores(ctx, b.nodes, asking, o.yes); err != nil {
		return err
	}
	if err := startNodes(coreCtx, home, sub, b.nodes); err != nil {
		return err
	}
	if err := watch(ctx, b, screen); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r := b.report()
	if len(r.Rows) == 0 {
		for _, n := range r.Skipped {
			fmt.Println("没测 " + n.Name + "：" + n.Skip)
		}
		return errors.New("没有测到结果")
	}
	var saved error
	if o.json != "" {
		saved = r.save(o.json)
	}
	return errors.Join(r.show(ctx, asking), saved) // 存不了文件，也要让用户看到结果
}

func parseOptions(args []string) (*options, error) {
	o := &options{}
	f := flag.NewFlagSet("proxylap", flag.ExitOnError)
	f.IntVar(&o.rounds, "rounds", defaultRounds, "测几`轮`")
	f.BoolVar(&o.speed, "speed", false, "另外测单线程速度，不再询问。会消耗较大的流量")
	f.BoolVar(&o.all, "all", false, fmt.Sprintf("每个节点都测满。不加时，节点超过 %d 个就先淘汰一些：%s", finalists, cutting(math.MaxInt, defaultRounds)))
	f.Func("node", "只测名字里带这个`字`的节点，可以写多次", func(s string) error { o.filters = append(o.filters, s); return nil })
	f.Func("url", "另外测这个`网址`，可以写多次", func(s string) error { o.urls = append(o.urls, s); return nil })
	f.StringVar(&o.json, "json", "", "把结果另存成这个 JSON `文件`")
	f.BoolVar(&o.yes, "y", false, "不提问，全部用默认选项")
	f.Usage = func() { fmt.Fprint(os.Stderr, usage); f.PrintDefaults() }
	// flag 遇到第一个不是选项的词就停下。接着解析，不然写在链接后面的选项会被悄悄忽略
	var words []string
	for f.Parse(args); f.NArg() > 0; f.Parse(args) {
		words, args = append(words, f.Arg(0)), f.Args()[1:]
	}
	o.rounds = max(1, min(50, o.rounds))
	switch {
	case len(words) > 1:
		return o, fmt.Errorf("只能写一个订阅链接，不认识后面的 %s", words[1])
	case len(words) == 1 && (words[0] == "clean" || words[0] == "version"):
		o.command = words[0]
	case len(words) == 1:
		o.link = words[0]
	}
	return o, nil
}

// ask 问订阅链接和要加测的网站。
func (o *options) ask(ctx context.Context) error {
	lipgloss.Println("\n  " + bold(paint(accent, "proxylap")) + paint(dim, "  测每个节点打开网页的速度") + "\n")
	var names []string
	for _, s := range defaultSites {
		names = append(names, s.Name)
	}
	more := ""
	err := ask(ctx, huh.NewInput().Title("订阅链接").Description("只用来取节点，不会保存").Value(&o.link).Validate(func(s string) error {
		if s = strings.TrimSpace(s); !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
			return errors.New("要以 http:// 或 https:// 开头")
		}
		return nil
	}), huh.NewInput().Title("还要测别的网站吗").Description("默认测 "+strings.Join(names, "、")+"。加测网址用空格隔开，不加直接回车").Value(&more).Validate(func(s string) error {
		for _, u := range strings.Fields(s) {
			if _, err := parseSite(u); err != nil {
				return err
			}
		}
		return nil
	}))
	o.urls = append(o.urls, strings.Fields(more)...)
	return err
}

// sites 是默认的网站加上用户自己加的，去掉重复的。
func (o *options) sites() ([]site, error) {
	sites := slices.Clone(defaultSites)
	for _, u := range o.urls {
		s, err := parseSite(u)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(sites, func(x site) bool { return x.URL == s.URL }) {
			sites = append(sites, s)
		}
	}
	return sites, nil
}

func clean() error {
	if err := os.RemoveAll(cacheDir()); err != nil {
		return err
	}
	fmt.Println("已删除 " + cacheDir())
	return nil
}

func printVersion() {
	v := "开发版"
	if i, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(i.Main.Version, "v") {
		v = i.Main.Version
	}
	fmt.Printf("proxylap %s（mihomo %s，yamabiko %s）\n", v, mihomoVersion, yamabikoVersion)
}

// workDir 建这次用的临时文件夹，顺便删掉以前没来得及删的。
func workDir() (string, error) {
	old, _ := filepath.Glob(filepath.Join(os.TempDir(), "proxylap-*"))
	for _, d := range old {
		if pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(d), "proxylap-")); err == nil && !processAlive(pid) {
			os.RemoveAll(d)
		}
	}
	d := filepath.Join(os.TempDir(), "proxylap-"+strconv.Itoa(os.Getpid()))
	err := os.Mkdir(d, 0o700)
	if os.IsExist(err) { // PID 可能重复使用，也不能复用别人预先建好的目录
		return os.MkdirTemp("", filepath.Base(d)+"-")
	}
	return d, err
}

// removeAll 删文件夹。内核刚退出时文件可能还占着，多试几次。
func removeAll(dir string) {
	for range 10 {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
