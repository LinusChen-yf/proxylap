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
	Full   float64 `json:"full"` // 加载完（load 和首屏最大内容里较晚的）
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
	var first, again float64
	var full []float64
	var firstOK, againOK int
	for _, x := range samples {
		s.Loads += 2
		if x.First.OK {
			firstOK++
			s.First += x.First.See
			first += x.First.See
			full = append(full, x.First.Full)
		} else {
			s.Failed++
			first += limit
			full = append(full, limit)
		}
		if x.Again.OK {
			againOK++
			s.Again += x.Again.See
			again += x.Again.See
		} else {
			s.Failed++
			again += limit
		}
	}
	n := float64(len(samples))
	if n == 0 {
		return s
	}
	s.First /= float64(max(1, firstOK))
	s.Again /= float64(max(1, againOK))
	s.Slow, s.Slowest = slow(full), slices.Max(full)
	s.Score = .5*points(first/n, .3, 6) + .25*points(again/n, .2, 3) + .25*points(s.Slow, 1, 20)
	return s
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
