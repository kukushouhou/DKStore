package platform

import (
	"encoding/json"
	"testing"
	"time"
)

func TestComposeStreamParser_LayerProgressAndRawANSIPreservation(t *testing.T) {
	parser := NewComposeStreamParser()

	// 1. ANSI 彩色与 \r 进度覆盖流：LogChunk 必须原样保留 ANSI/CR；
	//    仅有第一阶段登记行（Pulling fs layer + Already exists，尚无 Waiting/Downloading 且无预读总层数）时，
	//    分层切片暂存于 PendingLayers 而不提前对外暴露，防止分块到达时格数回缩闪烁
	chunk1 := "\x1b[1A\x1b[2K  6f837d52a1b9 Pulling fs layer\r\n  a1b2c3d4e5f6 Already exists\r\n"
	p1 := parser.Feed(chunk1)
	if p1.LogChunk != chunk1 {
		t.Fatalf("LogChunk must preserve raw ANSI/CR bytes, got %q", p1.LogChunk)
	}
	if len(p1.Layers) != 0 || p1.TotalLayers != 0 {
		t.Fatalf("expected visible Layers withheld before phase-2 event, got %+v", p1)
	}
	if len(p1.PendingLayers) != 2 || p1.PendingLayers[0].ID != "6f837d52a1b9" || p1.PendingLayers[0].Status != "waiting" || p1.PendingLayers[1].Status != "done" || !p1.PendingLayers[1].Cached {
		t.Fatalf("unexpected PendingLayers slice: %+v", p1.PendingLayers)
	}
	// 待下载层仍处于 waiting（0 字节），整体百分比必须保持在真实 0%，禁止硬编码假起步
	if p1.Percent != 0 {
		t.Fatalf("expected 0%% while uncached layer is still waiting, got %d", p1.Percent)
	}

	// 2. 分块截断 + \r 覆盖行解析下载字节与百分比（进入第二阶段 Downloading 后立即对外暴露完整 2 层）
	partA := "\r\x1b[2K  6f837d52a1b9 Downloading [=========>          ]  15.00MB/"
	parser.Feed(partA)
	partB := "30.00MB\r"
	p2 := parser.Feed(partB)
	if p2.TotalLayers != 2 || p2.CompletedLayers != 1 || len(p2.Layers) != 2 || !p2.Layers[1].Cached {
		t.Fatalf("expected 1/2 visible layers once Downloading begins, got %+v", p2)
	}
	if p2.Layers[0].Status != "downloading" || p2.Layers[0].Percent != 50 {
		t.Fatalf("expected downloading 50%%, got %+v", p2.Layers[0])
	}
	if p2.DownloadedBytes != 15_000_000 || p2.TotalBytes != 30_000_000 || p2.MaxLayerBytes != 30_000_000 {
		t.Fatalf("unexpected bytes %d / %d (max=%d)", p2.DownloadedBytes, p2.TotalBytes, p2.MaxLayerBytes)
	}
	if p2.Percent <= 0 || p2.Percent >= 85 {
		t.Fatalf("expected downloading percent between 1 and 84, got %d", p2.Percent)
	}

	// 3. Download complete → Extracting（无字节首帧不闪跳 50% 且清空残留压缩包大小）→ 带字节解压 → Pull complete → 容器重建
	pDlDone := parser.Feed("  6f837d52a1b9 Download complete\r\n")
	if pDlDone.Layers[0].Status != "downloaded" || pDlDone.Layers[0].Percent != 100 {
		t.Fatalf("expected downloaded 100%%, got %+v", pDlDone.Layers[0])
	}
	pExInit := parser.Feed("  6f837d52a1b9 Extracting\r\n")
	if pExInit.Layers[0].Status != "extracting" || pExInit.Layers[0].Percent != 0 || pExInit.Layers[0].Total != 0 || pExInit.Layers[0].SizeBytes != 30_000_000 {
		t.Fatalf("expected initial extracting 0%% with cleared total and preserved SizeBytes=30000000, got %+v", pExInit.Layers[0])
	}
	pExMid := parser.Feed("\r\x1b[2K  6f837d52a1b9 Extracting 13.50MB/34.73MB\r")
	if pExMid.Layers[0].Status != "extracting" || pExMid.Layers[0].Percent != 38 || pExMid.Layers[0].Total <= 30_000_000 {
		t.Fatalf("expected extracting 38%% with extracted total, got %+v", pExMid.Layers[0])
	}

	p3 := parser.Feed("  \x1b[32m✔\x1b[0m 6f837d52a1b9 Pull complete\r\n")
	if p3.CompletedLayers != 2 || p3.Percent != 85 {
		t.Fatalf("expected 2/2 done at 85%%, got completed=%d pct=%d", p3.CompletedLayers, p3.Percent)
	}

	p4 := parser.Feed(" \x1b[36mContainer card-bill-assistant-1  Recreating\x1b[0m\r\n")
	if p4.Phase != "recreating" || p4.Percent != 90 {
		t.Fatalf("expected recreating at 90%%, got phase=%s pct=%d", p4.Phase, p4.Percent)
	}
	// 交错缓冲尾随到达的层完成行不得将已进入 recreating 的阶段倒退回 pulling
	p5 := parser.Feed("  \x1b[32m✔\x1b[0m a1b2c3d4e5f6 Pull complete\r\n")
	if p5.Phase != "recreating" {
		t.Fatalf("expected phase to stay recreating after trailing layer line, got %s", p5.Phase)
	}
}

func TestComputeWeightedPullProgress_ManyWaitingLayersNeverJumpEarly(t *testing.T) {
	// 复现 21 层镜像：前 3 个小层完成，后 18 个大层仍在 waiting
	// 1) 预读到 Manifest 全量层体积时：2.4MB / 612.4MB -> 仅 ~0%..1%
	withSizes := make([]WeightedLayerInput, 21)
	for i := 0; i < 21; i++ {
		if i < 3 {
			withSizes[i] = WeightedLayerInput{Status: "done", DLCurrent: 800_000, DLTotal: 800_000, StagePct: 100}
		} else {
			withSizes[i] = WeightedLayerInput{Status: "waiting", DLTotal: 33_888_888, StagePct: 0}
		}
	}
	dl, tot, pct := ComputeWeightedPullProgress(withSizes)
	if dl != 2_400_000 || tot < 600_000_000 {
		t.Fatalf("expected full manifest total bytes, got %d / %d", dl, tot)
	}
	if pct > 5 {
		t.Fatalf("expected tiny percent (<5%%) when only 2.4MB/612MB done, got %d%%", pct)
	}

	// 2) 未能预读到等待层体积（DLTotal=0）兜底：也不得将 18 个等待层按 0B 漏算冲上 80%
	noSizes := make([]WeightedLayerInput, 21)
	for i := 0; i < 21; i++ {
		if i < 3 {
			noSizes[i] = WeightedLayerInput{Status: "done", DLCurrent: 800_000, DLTotal: 800_000, StagePct: 100}
		} else {
			noSizes[i] = WeightedLayerInput{Status: "waiting", DLTotal: 0, StagePct: 0}
		}
	}
	fallbackDL, fallbackTot, fallbackPct := ComputeWeightedPullProgress(noSizes)
	if fallbackDL != 2_400_000 || fallbackTot != 0 {
		t.Fatalf("expected downloaded=2400000 and totalBytes=0 while unknown waiting layers remain, got %d / %d", fallbackDL, fallbackTot)
	}
	if fallbackPct > 20 {
		t.Fatalf("expected fallback percent <= 20%% with 18/21 layers waiting, got %d%%", fallbackPct)
	}

	// 3) 流开局仅到达前几层 Already exists（后续新层尚未吐出 Pulling fs layer）时，严禁提前跳至 85%
	onlyCached := []WeightedLayerInput{
		{Status: "done", Cached: true, StagePct: 100},
		{Status: "done", Cached: true, StagePct: 100},
	}
	if _, _, cachedPct := ComputeWeightedPullProgress(onlyCached); cachedPct != 0 {
		t.Fatalf("expected 0%% when only cached layers seen mid-stream, got %d%%", cachedPct)
	}
}

func TestComposeStreamParser_FatalDaemonErrorDetection(t *testing.T) {
	parser := NewComposeStreamParser()
	parser.Feed("Pulling app ...\r\nError response from daemon: manifest for ghcr.io/org/app:v9.9.9 not found: manifest unknown\r\n")
	if parser.FatalError() == "" {
		t.Fatal("expected FatalError to detect daemon manifest unknown error")
	}
}

func TestPortBinding_UnmarshalFlexNumberAndString(t *testing.T) {
	raw := `[{"hostIp":"0.0.0.0","hostPort":8080,"containerPort":"80","protocol":""}]`
	var ports []PortBinding
	if err := json.Unmarshal([]byte(raw), &ports); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(ports) != 1 || ports[0].HostPort != "8080" || ports[0].ContainerPort != "80" || ports[0].Protocol != "tcp" {
		t.Fatalf("unexpected port binding: %+v", ports)
	}
}

func TestComposeStreamParser_LayerGatePrevents100PercentCachedFlash(t *testing.T) {
	sizes := map[string]int64{
		"111111111111": 5_000_000,
		"222222222222": 20_000_000,
		"333333333333": 10_000_000,
		"444444444444": 40_000_000,
	}
	parser := NewComposeStreamParserWithSizes(sizes)

	// 1) 硬门槛：开局率先到达 2 层 Already exists，绝不暴露 2/2 (100%) 假满绿，也不放入 PendingLayers
	pCached := parser.Feed(" 111111111111 Already exists\r\n 222222222222 Already exists\r\n")
	if len(pCached.Layers) != 0 || len(pCached.PendingLayers) != 0 || pCached.TotalLayers != 0 || pCached.Percent != 0 {
		t.Fatalf("cached-only prefix must withhold both Layers and PendingLayers, got %+v", pCached)
	}

	// 2) 第 3 层 Pulling fs layer 刚到、第 4 层尚未刷出（3 < expected 4）：暂存 PendingLayers，不提前闪出 2/3
	pMid := parser.Feed(" 333333333333 Pulling fs layer\r\n")
	if len(pMid.Layers) != 0 || len(pMid.PendingLayers) != 3 || pMid.TotalLayers != 0 {
		t.Fatalf("partial registration (3/4) should stay in PendingLayers, got %+v", pMid)
	}

	// 3) 信号 2：第 4 层到达达到预读去重层数 4 -> 零延迟立即放行 2/4
	pFull := parser.Feed(" 444444444444 Pulling fs layer\r\n")
	if len(pFull.Layers) != 4 || pFull.TotalLayers != 4 || pFull.CompletedLayers != 2 {
		t.Fatalf("expected immediate 2/4 unlock once seen layers match manifest count, got %+v", pFull)
	}

	// 4) 信号 3（无预读且无 Waiting 的 150ms 静默窗口兜底）与 100% 全缓存镜像流收尾放行
	pQuiet := NewComposeStreamParser()
	s0 := pQuiet.Feed(" aaaaaaaaaaaa Already exists\r\n bbbbbbbbbbbb Pulling fs layer\r\n")
	if len(s0.Layers) != 0 || len(s0.PendingLayers) != 2 {
		t.Fatalf("expected PendingLayers=2 at t=0 without Waiting, got %+v", s0)
	}
	time.Sleep(LayerRegistrationQuietWindow + 20*time.Millisecond)
	s1 := pQuiet.Snapshot("")
	if len(s1.Layers) != 2 || s1.TotalLayers != 2 || s1.CompletedLayers != 1 {
		t.Fatalf("expected quiet window to unlock 1/2 layers, got %+v", s1)
	}

	pAllCached := NewComposeStreamParser()
	if snap := pAllCached.Feed(" cccccccccccc Already exists\r\n dddddddddddd Already exists\r\n"); len(snap.Layers) != 0 {
		t.Fatalf("expected 100%% cached stream withheld during pulling, got %+v", snap)
	}
	var flushedSnap PullProgress
	pAllCached.FlushEmit(func(p PullProgress) {
		flushedSnap = p
	})
	if len(flushedSnap.Layers) != 2 || flushedSnap.CompletedLayers != 2 || flushedSnap.TotalLayers != 2 {
		t.Fatalf("expected FlushEmit to release 2/2 cached layers on stream completion, got %+v", flushedSnap)
	}
}
