package main

import (
	"math"
	"slices"
)

// 打开失败按这么多秒计入评分，也是一次打开最多等的时间。
const limit = 20.0

// load 是打开一次网页的结果，时间单位是秒。
type load struct {
	OK     bool    `json:"ok"`
	See    float64 `json:"see"`  // 看到内容（FCP）
	Full   float64 `json:"full"` // 加载完（load 和首屏最大内容里较晚的，再次打开时不等后者）
	Proto  string  `json:"proto,omitempty"`
	Reused bool    `json:"reused,omitempty"`
	Err    string  `json:"err,omitempty"`
}

type sample struct {
	First load `json:"first"` // 全新的浏览器第一次打开
	Again load `json:"again"` // 关掉标签再打开
}

type stats struct {
	Score   float64 `json:"score"`
	First   float64 `json:"first"`   // 首次看到内容的平均时间，只算成功的
	Again   float64 `json:"again"`   // 再次看到内容的平均时间
	Slow    float64 `json:"slow"`    // 首次加载完，三次里最慢的大约要多久，失败按 limit 算
	Slowest float64 `json:"slowest"` // 首次加载完最慢的一次
	Failed  int     `json:"failed"`
	Loads   int     `json:"loads"`
}

// points 把时间换成 0 到 100 分：good 秒以内满分，bad 秒以上 0 分，中间按倍数算。
// 标准是固定的，所以不同日子、不同节点的分数可以直接比。
func points(t, good, bad float64) float64 {
	return 100 * max(0, min(1, math.Log(bad/t)/math.Log(bad/good)))
}

// slow 是从快到慢排在三分之二处的时间，大约是三次里最慢的那次。
// 不用最大值：测得越多，最大值越大，轮数不同的分数就没法比了。
func slow(times []float64) float64 {
	t := slices.Sorted(slices.Values(times))
	at := max(1, min(float64(len(t)), (float64(len(t))+1./3)*2/3+1./3)) // 样本少时也不偏低的算法
	i := int(at)
	if i == len(t) {
		return t[i-1]
	}
	return t[i-1] + (at-float64(i))*(t[i]-t[i-1])
}

func summarize(samples []sample) stats {
	var s stats
	var first, again []load
	var firstOK, againOK int
	for _, x := range samples {
		s.Loads += 2
		if x.First.OK {
			firstOK++
			s.First += x.First.See
		} else {
			s.Failed++
		}
		if x.Again.OK {
			againOK++
			s.Again += x.Again.See
		} else {
			s.Failed++
		}
		first, again = append(first, x.First), append(again, x.Again)
	}
	if len(samples) == 0 {
		return s
	}
	s.First /= float64(max(1, firstOK))
	s.Again /= float64(max(1, againOK))
	full := waits(first, func(l load) float64 { return l.Full })
	s.Slow, s.Slowest = slow(full), slices.Max(full)
	s.Score = rate(first, again)
	return s
}

// rate 是一个网站的评分。缺了首次或再次打开时，只按有的那部分算。
func rate(first, again []load) float64 {
	see := func(l load) float64 { return l.See }
	var sum, weight float64
	if len(first) > 0 {
		sum += .5*points(mean(waits(first, see)), .3, 6) + .25*points(slow(waits(first, func(l load) float64 { return l.Full })), 1, 20)
		weight += .75
	}
	if len(again) > 0 {
		sum += .25 * points(mean(waits(again, see)), .2, 3)
		weight += .25
	}
	return sum / weight
}

// waits 取出每次打开的用时，失败按 limit 算。
func waits(loads []load, of func(load) float64) []float64 {
	var l []float64
	for _, x := range loads {
		if x.OK {
			l = append(l, of(x))
		} else {
			l = append(l, limit)
		}
	}
	return l
}

func mean(l []float64) float64 {
	sum := 0.0
	for _, x := range l {
		sum += x
	}
	return sum / float64(len(l))
}

// overall 是一个节点在每个网站上的成绩和综合评分。
func overall(sites [][]sample) (all []stats, score float64) {
	for _, l := range sites {
		s := summarize(l)
		all = append(all, s)
		score += s.Score / float64(len(sites))
	}
	return all, score
}

// promise 是决定要不要继续测这个节点时用的分数。才测了一两轮，一次失败会扣掉很多分，
// 但可能只是碰巧，所以一共只失败过一次时不算那一次。最后的评分照样算。
func promise(sites [][]sample) float64 {
	failed, score := 0, 0.0
	bad := func(l load) bool { return !l.OK }
	for _, l := range sites {
		var first, again []load
		for _, x := range l {
			first, again = append(first, x.First), append(again, x.Again)
		}
		first, again = slices.DeleteFunc(first, bad), slices.DeleteFunc(again, bad)
		failed += 2*len(l) - len(first) - len(again)
		if len(first)+len(again) > 0 {
			score += rate(first, again) / float64(len(sites))
		}
	}
	if failed > 1 {
		_, score = overall(sites)
	}
	return score
}
