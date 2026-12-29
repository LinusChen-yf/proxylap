package main

import (
	"math"
	"slices"
)

// 请求失败按这么多秒计入评分，也是一次请求最多等的时间。
const limit = 20.0

// load 是请求一次网页的结果，时间单位是秒，从开始连接算起。
type load struct {
	OK      bool    `json:"ok"`
	Latency float64 `json:"latency"` // 多久有回应
	Full    float64 `json:"full"`    // 多久下载完网页本身
	Proto   string  `json:"proto,omitempty"`
	Err     string  `json:"err,omitempty"`
}

// stats 是一个节点在一个网站上的成绩。
type stats struct {
	Score   float64 `json:"score"`
	Latency float64 `json:"latency"` // 平均值，只算成功的
	Full    float64 `json:"full"`    // 平均值，只算成功的
	Slow    float64 `json:"slow"`    // 下载完要多久，十次里最慢的大约是多少，失败按 limit 算
	Slowest float64 `json:"slowest"` // 最慢的一次
	Failed  int     `json:"failed"`
	Loads   int     `json:"loads"`
}

// points 把时间换成 0 到 100 分：good 秒以内满分，bad 秒以上 0 分，中间按倍数算。
// 标准是固定的，所以不同日子、不同节点的分数可以直接比。
func points(t, good, bad float64) float64 {
	return 100 * max(0, min(1, math.Log(bad/t)/math.Log(bad/good)))
}

// percentile 是从快到慢排在 share 处的时间。
// 看慢的时候不用最大值：测得越多，最大值越大，轮数不同的分数就没法比了。
func percentile(times []float64, share float64) float64 {
	t := slices.Sorted(slices.Values(times))
	at := max(1, min(float64(len(t)), (float64(len(t))+1./3)*share+1./3)) // 样本少时也不偏低的算法
	i := int(at)
	if i == len(t) {
		return t[i-1]
	}
	return t[i-1] + (at-float64(i))*(t[i]-t[i-1])
}

// summarize 汇总请求一个网站的结果。
func summarize(loads []load) stats {
	s := stats{Loads: len(loads)}
	if s.Loads == 0 {
		return s
	}
	for _, l := range loads {
		if l.OK {
			s.Latency += l.Latency
			s.Full += l.Full
		} else {
			s.Failed++
		}
	}
	n := float64(max(1, s.Loads-s.Failed))
	s.Latency, s.Full = s.Latency/n, s.Full/n
	full := waits(loads)
	s.Slow, s.Slowest, s.Score = percentile(full, .9), slices.Max(full), rate(loads)
	return s
}

// rate 主要看多久下载完，其次看慢的时候要多久。丢包拖慢的就是这两项，延迟差别不大。
func rate(loads []load) float64 {
	full := waits(loads)
	return .6*points(mean(full), .3, 6) + .4*points(percentile(full, .9), .5, 10)
}

// waits 是每次多久下载完，失败按 limit 算。
func waits(loads []load) []float64 {
	var l []float64
	for _, x := range loads {
		if x.OK {
			l = append(l, x.Full)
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

// overall 是一个节点在每个网站上的成绩和它们的平均分。
func overall(sites [][]load) (all []stats, score float64) {
	for _, l := range sites {
		s := summarize(l)
		all = append(all, s)
		score += s.Score / float64(len(sites))
	}
	return all, score
}

// promise 是决定要不要继续测这个节点时用的分数。才测了一两轮，一次失败会扣掉很多分，
// 但可能只是碰巧，所以一共只失败过一次时不算那一次。最后的评分照样算。
func promise(sites [][]load) float64 {
	failed, score := 0, 0.0
	for _, l := range sites {
		ok := slices.DeleteFunc(slices.Clone(l), func(x load) bool { return !x.OK })
		failed += len(l) - len(ok)
		if len(ok) > 0 {
			score += rate(ok) / float64(len(sites))
		}
	}
	if failed > 1 {
		_, score = overall(sites)
	}
	return score
}
