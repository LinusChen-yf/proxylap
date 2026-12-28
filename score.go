package main

import "math"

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
	Slowest float64 `json:"slowest"` // 首次加载完最慢的一次
	Failed  int     `json:"failed"`
	Loads   int     `json:"loads"`
}

// points 把时间换成 0 到 100 分：good 秒以内满分，bad 秒以上 0 分，中间按倍数算。
// 标准是固定的，所以不同日子、不同节点的分数可以直接比。
func points(t, good, bad float64) float64 {
	return 100 * max(0, min(1, math.Log(bad/t)/math.Log(bad/good)))
}

func summarize(samples []sample) stats {
	var s stats
	var first, again, slowest float64
	var firstOK, againOK int
	for _, x := range samples {
		s.Loads += 2
		if x.First.OK {
			firstOK++
			s.First += x.First.See
			first += x.First.See
			slowest = max(slowest, x.First.Full)
		} else {
			s.Failed++
			first += limit
			slowest = limit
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
	s.Slowest = slowest
	s.Score = .5*points(first/n, .3, 6) + .25*points(again/n, .2, 3) + .25*points(slowest, 1, 20)
	return s
}
