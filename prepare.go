package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
)

// loadNodes 取订阅。通用链接要先有 mihomo 才能认出节点。
func loadNodes(ctx context.Context, home, link string) (*subscription, error) {
	fmt.Println("正在取订阅…")
	sub, err := fetch(ctx, link)
	if err != nil {
		return nil, fmt.Errorf("取不到订阅：%w", err)
	}
	if len(sub.links) > 0 {
		if err := fetchCore(ctx, mihomoCore); err != nil {
			return nil, err
		}
		l, err := listLinks(ctx, home, sub.links)
		if err != nil {
			return nil, fmt.Errorf("mihomo 解析不了这个订阅：%w", err)
		}
		sub.nodes = append(l, sub.nodes...)
		sub.tidy()
	}
	return sub, nil
}

// pick 留下名字里带 filter 的节点，并标出这台电脑测不了的。
func pick(nodes []*node, filter string) []*node {
	_, noFake := fakeTCP()
	var l []*node
	for _, n := range nodes {
		if !strings.Contains(strings.ToLower(n.Name), strings.ToLower(filter)) {
			continue
		}
		if n.usesFakeTCP() && n.Skip == "" {
			n.Skip = noFake
		}
		l = append(l, n)
	}
	return l
}

func count(nodes []*node) error {
	if len(nodes) == 0 {
		return errors.New("没有符合的节点")
	}
	var kinds []string
	n := map[string]int{}
	for _, x := range nodes {
		if n[x.Kind]++; n[x.Kind] == 1 {
			kinds = append(kinds, x.Kind)
		}
	}
	for i, k := range kinds {
		kinds[i] = fmt.Sprintf("%s %d", k, n[k])
	}
	fmt.Printf("找到 %d 个节点：%s\n", len(nodes), strings.Join(kinds, "、"))
	return nil
}

// openBrowser 找一个能用的浏览器。没有时问用户要不要只做请求测试，同意就返回 nil。
func openBrowser(ctx context.Context, home string, sites []site, asking bool) (*browser, error) {
	exe, name := findBrowser()
	if exe != "" {
		b := &browser{exe: exe, name: name, dir: home, hosts: newHosts(knownHosts...)}
		for _, s := range sites {
			b.hosts.add(s.host())
		}
		return b, nil
	}
	if !asking {
		return nil, errors.New("没有找到能用的浏览器。加上 -no-browser 可以只做请求测试")
	}
	yes, err := confirm(ctx, "没有找到能用的浏览器，只做请求测试吗？", "支持 Chrome、Edge、Brave 和 Vivaldi。请求测试只下载网页本身，比不出完整的打开速度")
	if err == nil && !yes {
		err = context.Canceled
	}
	return nil, err
}

// choose 让用户挑节点，默认全选。
func choose(ctx context.Context, b *bench) error {
	var options []huh.Option[*node]
	var picked, skipped []*node
	for _, n := range b.nodes {
		if n.Skip != "" {
			skipped = append(skipped, n)
			lipgloss.Println(paint(dim, "跳过 "+n.Name+"："+n.Skip))
			continue
		}
		options = append(options, huh.NewOption(n.Name+"  "+n.Kind, n).Selected(true))
		picked = append(picked, n)
	}
	if len(options) == 0 {
		return errors.New("没有能测的节点")
	}
	err := ask(ctx, huh.NewMultiSelect[*node]().Title("测哪些节点").DescriptionFunc(func() string {
		m, mb := b.estimate(picked)
		rounds := fmt.Sprintf("测 %d 轮", b.rounds)
		if b.cuts(len(picked)) {
			rounds = fmt.Sprintf("先测 %d 轮，前 %d 名测满 %d 轮", trial, finalists, b.rounds)
		}
		return fmt.Sprintf("选了 %d 个，%s，大约 %s、%.0f MB 流量。按回车开始", len(picked), rounds, minutes(m), mb)
	}, &picked).Options(options...).Height(min(len(options)+3, 20)).Value(&picked).Validate(func(l []*node) error {
		if len(l) == 0 {
			return errors.New("至少选一个")
		}
		return nil
	}))
	b.nodes = append(picked, skipped...)
	return err
}

// prepareCores 下载还没有的内核。yamabiko 要先问用户，不下载就跳过 tsubasa 节点。
func prepareCores(ctx context.Context, nodes []*node, asking, yes bool) error {
	var normal, tsubasa []*node
	for _, n := range nodes {
		switch {
		case n.Skip != "":
		case n.tsubasa != nil:
			tsubasa = append(tsubasa, n)
		default:
			normal = append(normal, n)
		}
	}
	if len(tsubasa) > 0 && !yamabikoCore.ready() {
		if asking {
			var err error
			yes, err = confirm(ctx, fmt.Sprintf("有 %d 个 tsubasa 节点，要下载 yamabiko 来测吗？", len(tsubasa)),
				fmt.Sprintf("从 GitHub 下载，%d MB，只放在缓存文件夹，不安装。选「否」会跳过这些节点", yamabikoCore.megabytes))
			if err != nil {
				return err
			}
		}
		if yes {
			if err := fetchCore(ctx, yamabikoCore); err != nil {
				return err
			}
		} else {
			for _, n := range tsubasa {
				n.Skip = "没有下载 yamabiko"
			}
		}
	}
	if len(normal) > 0 {
		return fetchCore(ctx, mihomoCore)
	}
	return nil
}

// fetchCore 下载一个内核并显示进度，已经有了就什么都不做。
func fetchCore(ctx context.Context, c core) error {
	if c.ready() {
		return nil
	}
	tty := term.IsTerminal(os.Stdout.Fd())
	title := fmt.Sprintf("下载 %s %s（%d MB）", c.name, c.version, c.megabytes)
	fmt.Print(title)
	last := time.Time{}
	err := c.get(ctx, func(done float64) {
		if tty && time.Since(last) > 100*time.Millisecond {
			last = time.Now()
			lipgloss.Printf("\r%s  %s %3.0f%%", title, bar(done, 30, accent), done*100)
		}
	})
	if err != nil {
		fmt.Println()
		return err
	}
	if tty {
		lipgloss.Printf("\r%s  %s 100%%", title, bar(1, 30, green))
	}
	fmt.Println("  完成")
	return nil
}

// startNodes 给每个要测的节点开好本机端口。单个节点出问题只跳过它自己。
func startNodes(ctx context.Context, home string, sub *subscription, nodes []*node) error {
	card, ok := physicalNIC()
	if !ok {
		lipgloss.Println(paint(yellow, "没有找到物理网卡。如果开着代理软件的 TUN 模式，请先关掉，不然结果不准"))
	}
	fmt.Println("正在连接节点…")
	var wg sync.WaitGroup
	var normal []*node
	for _, n := range nodes {
		if n.Skip != "" {
			continue
		}
		if n.tsubasa == nil {
			normal = append(normal, n)
			continue
		}
		wg.Go(func() {
			if err := startYamabiko(ctx, home, card, n); err != nil {
				n.Skip = err.Error()
			}
		})
	}
	var err error
	if len(normal) > 0 {
		err = startMihomo(ctx, home, card, sub, normal)
	}
	wg.Wait()
	return errors.Join(err, ctx.Err())
}

// testable 是没有被跳过的节点。
func testable(nodes []*node) []*node {
	return slices.DeleteFunc(slices.Clone(nodes), func(n *node) bool { return n.Skip != "" })
}
