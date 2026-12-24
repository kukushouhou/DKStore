package platform

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reANSI = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[a-zA-Z]|\][^\x07]*\x07)`)
	// 匹配 Docker / Docker Compose 输出的 8~16 位十六进制镜像层行（兼容前导勾选符/旋转符或冒号）
	reComposeLayer = regexp.MustCompile(`^(?:[^\w\n\r]*\s+)?([0-9a-f]{8,16})(?::|\s+)\s*(.+)$`)
	// 匹配形如 "18.42MB/31.60MB" 或 "512 kB / 1.2 MB" 的字节进度对
	reBytePair = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*([KMGTPE]?i?B)\s*/\s*(\d+(?:\.\d+)?)\s*([KMGTPE]?i?B)`)
)

// StripANSI 去除字符串中的 ANSI 转义控制序列（仅用于文本行解析，不影响发给 xterm 的原始流）。
func StripANSI(s string) string {
	return reANSI.ReplaceAllString(s, "")
}

// LookupLayerSize 根据 Docker 输出的短层 ID（通常为 8~16 位十六进制前缀）在预读的 Manifest 层体积字典中匹配真实压缩字节数。
func LookupLayerSize(sizes map[string]int64, layerID string) int64 {
	if len(sizes) == 0 {
		return 0
	}
	id := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(layerID, "sha256:")))
	if id == "" {
		return 0
	}
	if sz, ok := sizes[id]; ok && sz > 0 {
		return sz
	}
	if len(id) < 8 {
		return 0
	}
	for k, sz := range sizes {
		if sz <= 0 {
			continue
		}
		if strings.HasPrefix(k, id) || strings.HasPrefix(id, k) {
			return sz
		}
	}
	return 0
}

// WeightedLayerInput 描述单层用于计算整体拉取百分比与真实总流量的输入状态。
type WeightedLayerInput struct {
	Status    string // waiting | downloading | downloaded | extracting | done
	Cached    bool   // true 表示本地 Already exists 复用层
	SizeBytes int64  // 该层在 Manifest 中的固有压缩总字节数（含本地复用层）
	DLCurrent int64  // 已下载压缩字节数
	DLTotal   int64  // 该层待下载压缩总字节数
	StagePct  int    // 当前阶段（下载或解压）0..100 进度
}

// CollectUnseenLayerInputs 将 Manifest 预读字典中尚未在实时流中露面的镜像层（按 12 位短 ID 去重匹配）补充为 waiting 输入项，
// 防止前几个小层或缓存层先到达时总字节数与整体百分比提前冲顶。
func CollectUnseenLayerInputs(layerSizes map[string]int64, seenIDs []string) []WeightedLayerInput {
	if len(layerSizes) == 0 {
		return nil
	}
	var extra []WeightedLayerInput
	for k, sz := range layerSizes {
		if len(k) != 12 || sz <= 0 {
			continue
		}
		matched := false
		for _, sid := range seenIDs {
			clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(sid, "sha256:")))
			if clean != "" && (strings.HasPrefix(clean, k) || strings.HasPrefix(k, clean)) {
				matched = true
				break
			}
		}
		if !matched {
			extra = append(extra, WeightedLayerInput{
				Status:    "waiting",
				SizeBytes: sz,
				DLTotal:   sz,
			})
		}
	}
	return extra
}

// ComputeMaxLayerBytes 返回全量层（含已露面层与预读字典未露面层）中最大的单层固有压缩字节数，
// 供前端在流开局首帧起即按当前容器最大层的稳定相对比例分配格宽。
func ComputeMaxLayerBytes(items []WeightedLayerInput) int64 {
	var maxSz int64
	for _, it := range items {
		sz := it.SizeBytes
		if it.DLTotal > sz {
			sz = it.DLTotal
		}
		if sz > maxSz {
			maxSz = sz
		}
	}
	return maxSz
}

// ComputeWeightedPullProgress 按容器镜像全量层的真实完整总大小加权计算已就绪字节数、总字节数与整体百分比（0%..85%）：
//   - 尚未产生任何实际新层下载/解压前保持 0%（避免连接握手阶段误冲进度或流开局仅到达缓存层时锁死 85%）；
//   - 开始传输后将本地已复用层（Cached）的真实大小一并计入已就绪字节数、镜像总字节数与百分比权重，确保首页卡片进度与更新队列分层格完全一致；
//   - 新拉取层内下载占 70% 权重、解压占 30% 权重；若尚有未知大小的等待层，totalBytes 返回 0 杜绝假封顶，百分比按已知层平均体积估算权重。
func ComputeWeightedPullProgress(items []WeightedLayerInput) (downloadedBytes, totalBytes int64, pullPercent int) {
	if len(items) == 0 {
		return 0, 0, 0
	}

	hasUncached := false
	anyUncachedActive := false
	allDone := true
	hasUnknownPending := false
	var knownSizeSum int64
	knownSizeCount := 0
	var readyCurSum int64

	for _, it := range items {
		if it.Status != "done" {
			allDone = false
		}
		sz := it.SizeBytes
		if it.DLTotal > sz {
			sz = it.DLTotal
		}
		if it.Cached {
			if sz > 0 {
				readyCurSum += sz
				knownSizeSum += sz
				knownSizeCount++
			}
			continue
		}

		hasUncached = true
		cur := it.DLCurrent
		if (it.Status == "done" || it.Status == "extracting" || it.Status == "downloaded") && sz > cur {
			cur = sz
		}
		if cur > 0 || it.Status == "downloading" || it.Status == "downloaded" || it.Status == "extracting" || it.Status == "done" {
			anyUncachedActive = true
		}
		readyCurSum += cur
		if sz > 0 {
			knownSizeSum += sz
			knownSizeCount++
		} else if it.Status == "waiting" || it.Status == "downloading" {
			hasUnknownPending = true
		}
	}

	// 流中途若仅收到本地缓存层（尚未见到任何需下载层）或需下载层仍在连接握手前，严格保持 0%
	if !hasUncached || !anyUncachedActive {
		return 0, 0, 0
	}

	downloadedBytes = readyCurSum
	if hasUnknownPending {
		totalBytes = 0
	} else {
		totalBytes = knownSizeSum
		if downloadedBytes > totalBytes {
			totalBytes = downloadedBytes
		}
	}

	if allDone {
		return downloadedBytes, totalBytes, 85
	}

	unknownWeight := 1.0
	if knownSizeCount > 0 {
		unknownWeight = float64(knownSizeSum) / float64(knownSizeCount)
	}

	var weightedDone, weightTotal float64
	for _, it := range items {
		sz := it.SizeBytes
		if it.DLTotal > sz {
			sz = it.DLTotal
		}
		w := float64(sz)
		if w <= 0 {
			w = unknownWeight
		}
		if it.Cached || it.Status == "done" {
			weightedDone += w * 1.0
			weightTotal += w
			continue
		}
		sp := float64(it.StagePct)
		if sp < 0 {
			sp = 0
		}
		if sp > 100 {
			sp = 100
		}
		var frac float64
		switch it.Status {
		case "extracting":
			frac = 0.70 + 0.30*(sp/100.0)
		case "downloaded":
			frac = 0.70
		case "downloading":
			frac = 0.70 * (sp / 100.0)
		default:
			frac = 0.0
		}
		weightedDone += w * frac
		weightTotal += w
	}

	if weightTotal <= 0 {
		return downloadedBytes, totalBytes, 0
	}
	ratio := weightedDone / weightTotal
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	pct := int(math.Round(ratio * 85.0))
	if pct >= 85 && !allDone {
		pct = 84
	}
	return downloadedBytes, totalBytes, pct
}

// LayerRegistrationQuietWindow 是见到待下载新层（Pulling fs layer）后、在无 Waiting/Downloading 且无预读总层数匹配时等待同批注册行刷完的静默兜底窗口。
const LayerRegistrationQuietWindow = 150 * time.Millisecond

// CountExpectedManifestLayers 统计预读 Manifest 字典中去重后的 12 位短层 ID 数量。
func CountExpectedManifestLayers(layerSizes map[string]int64) int {
	if len(layerSizes) == 0 {
		return 0
	}
	n := 0
	for k, sz := range layerSizes {
		if len(k) == 12 && sz > 0 {
			n++
		}
	}
	return n
}

// PullLayerGate 统一判定拉取流的分层切片何时已出齐可对外展示（供 Compose 流与 Docker Engine API 流共用）：
//  1. 硬门槛：在 pulling 阶段且拉取流尚未结束前，若当前仅收到 Already exists 缓存层（尚无任何非缓存待下载层），绝不暴露半截全满绿条；
//  2. 就绪信号（跨过硬门槛后满足任一即锁定放行）：
//     - 信号 1：日志已进入第二阶段状态（出现 Waiting / Downloading / Verifying / Download complete / Extracting / 非缓存 Pull complete / Digest: / Status: 或阶段已离开 pulling）；
//     - 信号 2：已露面不同层数达到预读去重层数（expectedLayers > 0 && seenCount >= expectedLayers）；
//     - 信号 3：距离最后一个新层 ID 登记已静默超过 LayerRegistrationQuietWindow（150ms）。
type PullLayerGate struct {
	expectedLayers int
	ready          bool
	sawPhase2      bool
	lastNewLayerAt time.Time
}

// NewPullLayerGate 创建携带预读去重层数期望的分层就绪门控器。
func NewPullLayerGate(layerSizes map[string]int64) PullLayerGate {
	return PullLayerGate{
		expectedLayers: CountExpectedManifestLayers(layerSizes),
	}
}

// Ready 返回当前分层列表是否已锁定为就绪可展示。
func (g *PullLayerGate) Ready() bool {
	return g != nil && g.ready
}

// OnNewLayer 记录有新的镜像层短 ID 首次在流中登记。
func (g *PullLayerGate) OnNewLayer(now time.Time) {
	if g != nil {
		g.lastNewLayerAt = now
	}
}

// MarkPhase2 记录流中已出现第一阶段登记循环之后的排队/下载/解压/完成事件。
func (g *PullLayerGate) MarkPhase2() {
	if g != nil {
		g.sawPhase2 = true
	}
}

// OnStreamEnd 在镜像拉取收尾摘要行（Digest:/Status:/Pulled）或流结束时解锁全量已登记层（兼容 100% 全缓存镜像）。
func (g *PullLayerGate) OnStreamEnd() {
	if g != nil {
		g.ready = true
	}
}

// Filter 根据当前阶段与就绪信号过滤对外暴露的 Layers：
//   - 已就绪时返回 visible=fullLayers, pending=nil；
//   - 已跨过硬门槛（含非缓存层）但仍在短注册窗口内时返回 visible=nil, pending=fullLayers（供 150ms 静默定时器兜底）；
//   - 仅收到本地缓存层（未跨过硬门槛）时返回 visible=nil, pending=nil，彻底阻断 100% 假满绿快照。
func (g *PullLayerGate) Filter(now time.Time, phase string, fullLayers []LayerProgress) (visible []LayerProgress, pending []LayerProgress, totalLayers int, completedLayers int) {
	if len(fullLayers) == 0 {
		return nil, nil, 0, 0
	}
	completed := 0
	hasUncached := false
	for _, l := range fullLayers {
		if l.Status == "done" {
			completed++
		}
		if !l.Cached {
			hasUncached = true
		}
	}
	if phase != "" && phase != "pulling" && phase != "precheck" {
		g.ready = true
	} else if !g.ready && hasUncached {
		if g.sawPhase2 ||
			(g.expectedLayers > 0 && len(fullLayers) >= g.expectedLayers) ||
			(!g.lastNewLayerAt.IsZero() && now.Sub(g.lastNewLayerAt) >= LayerRegistrationQuietWindow) {
			g.ready = true
		}
	}
	if g.ready {
		return fullLayers, nil, len(fullLayers), completed
	}
	if hasUncached {
		return nil, fullLayers, 0, 0
	}
	return nil, nil, 0, 0
}

type composeLayerMeta struct {
	cached    bool
	dlCurrent int64
	dlTotal   int64
}

// ComposeStreamParser 解析 docker compose pull / up -d 或群晖 build_stream 的实时流式输出，
// 维护有序镜像层进度切片、阶段状态与致命错误检测，同时保留未修改的原始终端块供 @xterm/xterm 渲染。
type ComposeStreamParser struct {
	pending    string
	order      []string
	layers     map[string]*LayerProgress
	meta       map[string]*composeLayerMeta
	layerSizes map[string]int64
	gate       PullLayerGate
	phase      string
	statusText string
	fatalErr   string
}

// NewComposeStreamParser 创建流式输出解析器。
func NewComposeStreamParser() *ComposeStreamParser {
	return NewComposeStreamParserWithSizes(nil)
}

// NewComposeStreamParserWithSizes 创建携带预读镜像层真实体积字典的流式输出解析器。
func NewComposeStreamParserWithSizes(layerSizes map[string]int64) *ComposeStreamParser {
	return &ComposeStreamParser{
		layers:     make(map[string]*LayerProgress),
		meta:       make(map[string]*composeLayerMeta),
		layerSizes: layerSizes,
		gate:       NewPullLayerGate(layerSizes),
		phase:      "pulling",
		statusText: "Pulling images",
	}
}

// Feed 喂入一段原始字节流块，返回包含当前各层进度与原始 LogChunk 的 PullProgress。
func (p *ComposeStreamParser) Feed(rawChunk string) PullProgress {
	if rawChunk != "" {
		buf := p.pending + rawChunk
		start := 0
		for i := 0; i < len(buf); i++ {
			if buf[i] == '\r' || buf[i] == '\n' {
				if i > start {
					p.parseLine(buf[start:i])
				}
				start = i + 1
			}
		}
		p.pending = buf[start:]
	}
	return p.Snapshot(rawChunk)
}

// Flush 处理流结束时残留的最后一行（若无换行符结尾）并解锁已登记的全量镜像层。
func (p *ComposeStreamParser) Flush() {
	if p.pending != "" {
		p.parseLine(p.pending)
		p.pending = ""
	}
	p.gate.OnStreamEnd()
}

// FlushEmit 处理流结束残留行，若此前镜像层尚未对外解锁（如 100% 本地缓存镜像）则补发一次完整快照。
func (p *ComposeStreamParser) FlushEmit(emit func(PullProgress)) {
	wasReady := p.gate.Ready()
	p.Flush()
	if !wasReady && len(p.order) > 0 && emit != nil {
		emit(p.Snapshot(""))
	}
}

// FatalError 返回流中检测到的致命守护进程/仓库错误行（若无则为空串）。
func (p *ComposeStreamParser) FatalError() string {
	return p.fatalErr
}

// Snapshot 生成当前进度快照并附带指定的原始 LogChunk。
func (p *ComposeStreamParser) Snapshot(rawChunk string) PullProgress {
	rawCount := len(p.order)
	fullLayers := make([]LayerProgress, 0, rawCount)
	inputs := make([]WeightedLayerInput, 0, rawCount)
	for _, id := range p.order {
		lp := p.layers[id]
		if lp == nil {
			continue
		}
		fullLayers = append(fullLayers, *lp)
		mt := p.meta[id]
		if mt == nil {
			mt = &composeLayerMeta{dlCurrent: lp.Current, dlTotal: lp.Total}
		}
		inputs = append(inputs, WeightedLayerInput{
			Status:    lp.Status,
			Cached:    mt.cached,
			SizeBytes: lp.SizeBytes,
			DLCurrent: mt.dlCurrent,
			DLTotal:   mt.dlTotal,
			StagePct:  lp.Percent,
		})
	}
	inputs = append(inputs, CollectUnseenLayerInputs(p.layerSizes, p.order)...)

	downloadedBytes, totalBytes, pct := ComputeWeightedPullProgress(inputs)
	if p.phase == "recreating" {
		pct = 90
	}

	visibleLayers, pendingLayers, totalLayers, completedLayers := p.gate.Filter(time.Now(), p.phase, fullLayers)

	return PullProgress{
		Phase:           p.phase,
		StatusText:      p.statusText,
		TotalLayers:     totalLayers,
		CompletedLayers: completedLayers,
		DownloadedBytes: downloadedBytes,
		TotalBytes:      totalBytes,
		MaxLayerBytes:   ComputeMaxLayerBytes(inputs),
		Percent:         pct,
		Layers:          visibleLayers,
		PendingLayers:   pendingLayers,
		LogChunk:        rawChunk,
	}
}

func (p *ComposeStreamParser) parseLine(rawLine string) {
	clean := strings.TrimSpace(StripANSI(rawLine))
	if clean == "" {
		return
	}

	lower := strings.ToLower(clean)
	// 检测明显的守护进程、Compose CLI 校验或仓库拉取致命错误
	if p.fatalErr == "" {
		for _, marker := range []string{
			"error response from daemon:",
			"pull access denied",
			"unauthorized:",
			"401 unauthorized",
			"403 forbidden",
			"authentication required",
			"no basic auth credentials",
			"access forbidden",
			": denied",
			"denied:",
			"toomanyrequests",
			"pull rate limit",
			"429 too many requests",
			"manifest unknown",
			"no matching manifest",
			"unexpected status from head request",
			"unexpected status code",
			"failed to solve:",
			"yaml: ",
			"additional properties ",
			"invalid reference format",
			"invalid interpolation format",
			"invalid mount config",
			"refers to undefined volume",
			"refers to undefined network",
			"dependency failed to start:",
			"encountered errors while bringing up the project",
			"declared as external, but could not be found",
			"bind source path does not exist",
			"address already in use",
			"port is already allocated",
			"no space left on device",
			"failed to create shim task",
			"oci runtime create failed",
		} {
			if strings.Contains(lower, marker) {
				p.fatalErr = clean
				break
			}
		}
		if p.fatalErr == "" && strings.HasPrefix(lower, "validating ") && strings.Contains(lower, ": ") {
			p.fatalErr = clean
		}
		if p.fatalErr == "" && !strings.Contains(lower, " warning ") {
			for _, pfx := range []string{
				`error get "http`,
				`error head "http`,
				"failed to do request:",
				"failed to copy:",
				"rpc error: code =",
			} {
				if strings.Contains(lower, pfx) {
					p.fatalErr = clean
					break
				}
			}
		}
		if p.fatalErr == "" && ((strings.HasPrefix(lower, "network ") || strings.HasPrefix(lower, "volume ")) && strings.Contains(lower, " not found")) {
			p.fatalErr = clean
		}
	}

	if m := reComposeLayer.FindStringSubmatch(clean); m != nil {
		id := m[1]
		rest := strings.TrimSpace(m[2])
		if p.applyLayerUpdate(id, rest) {
			return
		}
	}

	// 识别容器重建阶段行（如 "Container web-1 Recreating" / "Container web-1 Started"）
	if strings.Contains(lower, "container ") &&
		(strings.Contains(lower, "recreating") ||
			strings.Contains(lower, "recreated") ||
			strings.Contains(lower, "creating") ||
			strings.Contains(lower, "created") ||
			strings.Contains(lower, "starting") ||
			strings.Contains(lower, "started")) {
		p.phase = "recreating"
		p.statusText = clean
		// 进入重建阶段时将所有已知层标记为 done
		for _, id := range p.order {
			if lp := p.layers[id]; lp != nil && lp.Status != "done" {
				lp.Status = "done"
				if lp.Total > 0 {
					lp.Current = lp.Total
				}
				lp.Percent = 100
			}
			if mt := p.meta[id]; mt != nil && !mt.cached && mt.dlTotal > 0 {
				mt.dlCurrent = mt.dlTotal
			}
		}
		return
	}

	if strings.Contains(lower, "pulling ") {
		p.statusText = clean
	}
}

func (p *ComposeStreamParser) applyLayerUpdate(id, rest string) bool {
	rl := strings.ToLower(rest)
	var status string
	isCached := false
	isPhase2 := false
	switch {
	case strings.HasPrefix(rl, "pulling fs layer"):
		status = "waiting"
	case strings.HasPrefix(rl, "waiting"):
		status = "waiting"
		isPhase2 = true
	case strings.HasPrefix(rl, "downloading"):
		status = "downloading"
		isPhase2 = true
	case strings.HasPrefix(rl, "verifying checksum"), strings.HasPrefix(rl, "download complete"):
		status = "downloaded"
		isPhase2 = true
	case strings.HasPrefix(rl, "extracting"):
		status = "extracting"
		isPhase2 = true
	case strings.HasPrefix(rl, "already exists"):
		status = "done"
		isCached = true
	case strings.HasPrefix(rl, "pull complete"), strings.HasPrefix(rl, "pulled"):
		status = "done"
		isPhase2 = true
	default:
		return false
	}

	lp, exists := p.layers[id]
	if !exists {
		knownSz := LookupLayerSize(p.layerSizes, id)
		lp = &LayerProgress{ID: id, Status: "waiting", Total: knownSz, SizeBytes: knownSz}
		p.layers[id] = lp
		p.meta[id] = &composeLayerMeta{dlTotal: knownSz}
		p.order = append(p.order, id)
		p.gate.OnNewLayer(time.Now())
	}
	if isPhase2 {
		p.gate.MarkPhase2()
	}
	mt := p.meta[id]
	if mt == nil {
		mt = &composeLayerMeta{dlTotal: lp.Total}
		p.meta[id] = mt
	}

	cur, tot, hasBytes := parseByteProgress(rest)

	switch status {
	case "waiting":
		if lp.Status == "" || lp.Status == "waiting" {
			lp.Status = "waiting"
			lp.Percent = 0
		}
	case "downloading":
		if lp.Status != "done" && lp.Status != "extracting" && lp.Status != "downloaded" {
			lp.Status = "downloading"
			if hasBytes {
				if tot > mt.dlTotal {
					mt.dlTotal = tot
				}
				if mt.dlTotal > lp.SizeBytes {
					lp.SizeBytes = mt.dlTotal
				}
				if cur > mt.dlCurrent {
					mt.dlCurrent = cur
				}
				lp.Total = mt.dlTotal
				lp.Current = mt.dlCurrent
			}
			if mt.dlTotal > 0 {
				pct := int(mt.dlCurrent * 100 / mt.dlTotal)
				if pct > 99 {
					pct = 99
				}
				if pct > lp.Percent {
					lp.Percent = pct
				}
			}
		}
	case "downloaded":
		if lp.Status != "done" && lp.Status != "extracting" {
			lp.Status = "downloaded"
			if mt.dlTotal > lp.SizeBytes {
				lp.SizeBytes = mt.dlTotal
			}
			if mt.dlTotal > 0 {
				mt.dlCurrent = mt.dlTotal
				lp.Total = mt.dlTotal
				lp.Current = mt.dlTotal
			}
			lp.Percent = 100
		}
	case "extracting":
		if lp.Status != "done" {
			prevStatus := lp.Status
			lp.Status = "extracting"
			if mt.dlTotal > 0 {
				mt.dlCurrent = mt.dlTotal
			}
			if hasBytes && tot > 0 {
				lp.Current = cur
				lp.Total = tot
				pct := int(cur * 100 / tot)
				if pct > 99 {
					pct = 99
				}
				lp.Percent = pct
			} else if prevStatus != "extracting" {
				lp.Current = 0
				lp.Total = 0
				lp.Percent = 0
			}
		}
	case "done":
		lp.Status = "done"
		if isCached {
			mt.cached = true
			lp.Cached = true
			mt.dlCurrent = 0
			mt.dlTotal = 0
			lp.Current = 0
			lp.Total = 0
		} else {
			if mt.dlTotal > 0 {
				mt.dlCurrent = mt.dlTotal
				lp.Total = mt.dlTotal
				lp.Current = mt.dlTotal
			} else if lp.Total > 0 {
				lp.Current = lp.Total
			}
		}
		lp.Percent = 100
	}

	if p.phase != "recreating" {
		p.phase = "pulling"
	}
	p.statusText = id + ": " + status
	return true
}

func parseByteProgress(s string) (cur int64, tot int64, ok bool) {
	m := reBytePair.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	cVal, err1 := strconv.ParseFloat(m[1], 64)
	tVal, err2 := strconv.ParseFloat(m[3], 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return int64(cVal * unitMultiplier(m[2])), int64(tVal * unitMultiplier(m[4])), true
}

func unitMultiplier(unit string) float64 {
	switch strings.ToUpper(strings.TrimSpace(unit)) {
	case "B":
		return 1
	case "KB":
		return 1000
	case "KIB":
		return 1024
	case "MB":
		return 1000 * 1000
	case "MIB":
		return 1024 * 1024
	case "GB":
		return 1000 * 1000 * 1000
	case "GIB":
		return 1024 * 1024 * 1024
	case "TB":
		return 1000 * 1000 * 1000 * 1000
	case "TIB":
		return 1024 * 1024 * 1024 * 1024
	default:
		return 1
	}
}
