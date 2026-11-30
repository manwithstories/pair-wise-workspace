// Package graph 基于轨道依赖关系执行拓扑排序与结构校验。
package graph

import (
	"medialine/internal/timeline"
)

// Node 是排序结果中的一个轨道节点。
type Node struct {
	TrackID string
	// Indegree 为入度（上游依赖数），排序完成时应为 0。
	Indegree int
}

// Order 对时间线轨道按依赖做 Kahn 拓扑排序。
// 缺边（依赖了不存在的轨道）、环路或缺失轨道均拒绝并报告节点。
func Order(tl *timeline.Timeline) ([]Node, error) {
	n := len(tl.Tracks)
	index := make(map[string]int, n)
	indegree := make(map[string]int, n)
	adj := make(map[string][]string, n)
	for i := range tl.Tracks {
		id := tl.Tracks[i].ID
		if _, dup := index[id]; dup {
			return nil, timeline.NewInputError(id, "", "轨道 ID 重复")
		}
		index[id] = i
		indegree[id] = 0
	}

	for i := range tl.Tracks {
		tr := &tl.Tracks[i]
		for _, dep := range tr.DependsOn {
			if _, ok := index[dep]; !ok {
				// 缺边：依赖指向不存在的轨道。
				return nil, timeline.NewInputError(tr.ID, dep, "轨道依赖了缺失的上游轨道")
			}
			adj[dep] = append(adj[dep], tr.ID)
			indegree[tr.ID]++
		}
	}

	// Kahn：按轨道在输入中的顺序入队，保证无依赖冲突时结果确定。
	queue := make([]string, 0, n)
	for i := range tl.Tracks {
		id := tl.Tracks[i].ID
		if indegree[id] == 0 {
			queue = append(queue, id)
		}
	}
	order := make([]Node, 0, n)
	head := 0
	for head < len(queue) {
		id := queue[head]
		head++
		order = append(order, Node{TrackID: id, Indegree: indegree[id]})
		for _, next := range adj[id] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}

	if len(order) != n {
		// 剩余入度 > 0 的节点构成环路（或依赖环上的节点）。
		var cyclic []string
		for i := range tl.Tracks {
			id := tl.Tracks[i].ID
			if indegree[id] > 0 {
				cyclic = append(cyclic, id)
			}
		}
		return nil, timeline.NewInputError("", firstNode(cyclic),
			"轨道依赖存在环路，环上节点: %v", cyclic)
	}
	return order, nil
}

func firstNode(nodes []string) string {
	if len(nodes) == 0 {
		return ""
	}
	return nodes[0]
}
