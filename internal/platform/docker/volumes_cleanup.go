package docker

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/kukushouhou/DKStore/internal/platform"
	"gopkg.in/yaml.v3"
)

// IsAnonymousVolumeName 判断卷名是否为 Docker 自动生成的 64 位十六进制匿名卷 ID。
func IsAnonymousVolumeName(name string) bool {
	return isAnonymousVolumeID(strings.ToLower(strings.TrimSpace(name)))
}

// NormalizeComposeProjectPrefix 按 Docker Compose v2 规则将项目名归一化为卷/网络前缀（小写，仅保留 [a-z0-9_-] 且以字母或数字开头）。
func NormalizeComposeProjectPrefix(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return ""
	}
	var sb strings.Builder
	for i := 0; i < len(lower); i++ {
		c := lower[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if sb.Len() == 0 {
			if isAlnum {
				sb.WriteByte(c)
			}
			continue
		}
		if isAlnum || c == '_' || c == '-' {
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// ComposeDeclaredVolume 描述 Compose YAML 中声明或挂载的命名数据卷。
type ComposeDeclaredVolume struct {
	Key        string
	VolumeName string
	Target     string
	External   bool
	ReadOnly   bool
	Services   []string
}

// ComposeDeclaredBind 描述 Compose YAML 中服务挂载的宿主机目录或单文件。
type ComposeDeclaredBind struct {
	HostPath string
	Target   string
	ReadOnly bool
	Services []string
}

type composeTopVolMeta struct {
	defined    bool
	customName string
	external   bool
}

func parseComposeTopVolMeta(rawVal any, env map[string]string) composeTopVolMeta {
	meta := composeTopVolMeta{defined: true}
	m, ok := rawVal.(map[string]any)
	if !ok || m == nil {
		return meta
	}
	if custom, ok := m["name"].(string); ok {
		if expanded := strings.TrimSpace(ExpandEnv(custom, env)); expanded != "" {
			meta.customName = expanded
		}
	}
	switch ext := m["external"].(type) {
	case bool:
		meta.external = ext
	case string:
		meta.external = strings.EqualFold(strings.TrimSpace(ext), "true")
	case map[string]any:
		meta.external = true
		if extName, ok := ext["name"].(string); ok && meta.customName == "" {
			if expanded := strings.TrimSpace(ExpandEnv(extName, env)); expanded != "" {
				meta.customName = expanded
			}
		}
	}
	return meta
}

func resolveComposeVolumeName(volKey string, meta composeTopVolMeta, projPrefix string) string {
	if meta.customName != "" {
		return meta.customName
	}
	if meta.external || projPrefix == "" {
		return volKey
	}
	return projPrefix + "_" + volKey
}

// ParseComposeDeclaredResources 解析 Compose YAML 中的项目名、命名数据卷及宿主机绑定挂载（自动结合 .env 变量插值）。
func ParseComposeDeclaredResources(
	yamlBytes []byte,
	workDir string,
	projectName string,
	env map[string]string,
) (vols []ComposeDeclaredVolume, binds []ComposeDeclaredBind, resolvedProjName string) {
	var doc struct {
		Name     string `yaml:"name"`
		Services map[string]struct {
			Volumes []any `yaml:"volumes"`
		} `yaml:"services"`
		Volumes map[string]any `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil {
		return nil, nil, strings.TrimSpace(projectName)
	}

	declName := strings.TrimSpace(ExpandEnv(doc.Name, env))
	effProj := strings.TrimSpace(projectName)
	if effProj == "" {
		effProj = declName
	}
	if effProj == "" && env != nil {
		effProj = strings.TrimSpace(env["COMPOSE_PROJECT_NAME"])
	}
	if effProj == "" && strings.TrimSpace(workDir) != "" {
		cleanWD := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workDir), "\\", "/"), "/")
		if base := path.Base(cleanWD); base != "" && base != "." && base != "/" {
			effProj = base
		}
	}
	projPrefix := NormalizeComposeProjectPrefix(effProj)
	if projPrefix == "" {
		projPrefix = strings.ToLower(effProj)
	}

	topMeta := make(map[string]composeTopVolMeta, len(doc.Volumes))
	for k, rawVal := range doc.Volumes {
		vk := strings.TrimSpace(k)
		if vk != "" {
			topMeta[vk] = parseComposeTopVolMeta(rawVal, env)
		}
	}

	svcNames := make([]string, 0, len(doc.Services))
	for s := range doc.Services {
		svcNames = append(svcNames, s)
	}
	sort.Strings(svcNames)

	volIndex := make(map[string]int)
	bindIndex := make(map[string]int)

	recordVol := func(volKey, target string, ro bool, svc string) {
		volKey = strings.TrimSpace(volKey)
		if volKey == "" {
			return
		}
		meta := topMeta[volKey]
		actualName := resolveComposeVolumeName(volKey, meta, projPrefix)
		if actualName == "" || IsAnonymousVolumeName(actualName) {
			return
		}
		if idx, exists := volIndex[actualName]; exists {
			item := &vols[idx]
			if item.Target == "" && target != "" {
				item.Target = target
			}
			if !ro {
				item.ReadOnly = false
			}
			if svc != "" && !containsString(item.Services, svc) {
				item.Services = append(item.Services, svc)
			}
			return
		}
		var svcs []string
		if svc != "" {
			svcs = []string{svc}
		}
		volIndex[actualName] = len(vols)
		vols = append(vols, ComposeDeclaredVolume{
			Key:        volKey,
			VolumeName: actualName,
			Target:     strings.TrimSpace(target),
			External:   meta.external,
			ReadOnly:   ro,
			Services:   svcs,
		})
	}

	recordBind := func(rawSrc, target string, ro bool, svc string) {
		hp := resolveComposeMountHostPath(workDir, rawSrc)
		if hp == "" {
			return
		}
		if idx, exists := bindIndex[hp]; exists {
			item := &binds[idx]
			if item.Target == "" && target != "" {
				item.Target = target
			}
			if !ro {
				item.ReadOnly = false
			}
			if svc != "" && !containsString(item.Services, svc) {
				item.Services = append(item.Services, svc)
			}
			return
		}
		var svcs []string
		if svc != "" {
			svcs = []string{svc}
		}
		bindIndex[hp] = len(binds)
		binds = append(binds, ComposeDeclaredBind{
			HostPath: hp,
			Target:   strings.TrimSpace(target),
			ReadOnly: ro,
			Services: svcs,
		})
	}

	for _, svcName := range svcNames {
		svcBody := doc.Services[svcName]
		for _, entry := range svcBody.Volumes {
			switch v := entry.(type) {
			case string:
				expanded := strings.TrimSpace(ExpandEnv(v, env))
				if expanded == "" {
					continue
				}
				fields := SplitComposeColonFields(expanded)
				if len(fields) < 2 {
					continue
				}
				src := strings.TrimSpace(fields[0])
				dst := strings.TrimSpace(fields[1])
				if src == "" {
					continue
				}
				ro := false
				if len(fields) >= 3 {
					for _, opt := range strings.Split(fields[2], ",") {
						if strings.EqualFold(strings.TrimSpace(opt), "ro") {
							ro = true
							break
						}
					}
				}
				if isHostMountSourceSyntax(src) {
					recordBind(src, dst, ro, svcName)
				} else {
					recordVol(src, dst, ro, svcName)
				}
			case map[string]any:
				typ := strings.ToLower(strings.TrimSpace(anyToString(v["type"])))
				src := strings.TrimSpace(ExpandEnv(anyToString(v["source"]), env))
				dst := strings.TrimSpace(ExpandEnv(anyToString(v["target"]), env))
				if src == "" {
					continue
				}
				ro := false
				switch rv := v["read_only"].(type) {
				case bool:
					ro = rv
				case string:
					ro = strings.EqualFold(strings.TrimSpace(rv), "true")
				}
				if typ == "bind" || (typ == "" && isHostMountSourceSyntax(src)) {
					recordBind(src, dst, ro, svcName)
				} else if typ == "volume" || typ == "" {
					recordVol(src, dst, ro, svcName)
				}
			}
		}
	}

	// 补充顶层 volumes 中已声明但未在当前 services 中挂载的非外部命名卷（按字典序稳定输出）
	if len(topMeta) > 0 {
		topKeys := make([]string, 0, len(topMeta))
		for k := range topMeta {
			topKeys = append(topKeys, k)
		}
		sort.Strings(topKeys)
		for _, k := range topKeys {
			meta := topMeta[k]
			actualName := resolveComposeVolumeName(k, meta, projPrefix)
			if actualName == "" || IsAnonymousVolumeName(actualName) {
				continue
			}
			if _, exists := volIndex[actualName]; !exists {
				volIndex[actualName] = len(vols)
				vols = append(vols, ComposeDeclaredVolume{
					Key:        k,
					VolumeName: actualName,
					External:   meta.external,
				})
			}
		}
	}

	return vols, binds, effProj
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// VolumeCleanSpec 描述一条待通过 Compose down --volumes 清理的命名数据卷声明（Key 对应原项目 com.docker.compose.volume 标签键）。
type VolumeCleanSpec struct {
	Key        string
	VolumeName string
}

// BuildVolumeCleanYAML 构造精确匹配指定卷键名与真实卷名的最小合法 Compose 配置。
// image 为空时默认使用 scratch（零容器启动模式）；withNoopContainerOpts=true 时附加 network_mode: none 与 restart: "no" 供本地缓存镜像瞬间挂载后清理。
func BuildVolumeCleanYAML(image string, withNoopContainerOpts bool, specs []VolumeCleanSpec) string {
	img := strings.TrimSpace(image)
	if img == "" {
		img = "scratch"
	}
	var cleanSpecs []VolumeCleanSpec
	seenVol := make(map[string]bool, len(specs))
	seenKey := make(map[string]bool, len(specs))
	for i, raw := range specs {
		vn := strings.TrimSpace(raw.VolumeName)
		if vn == "" || seenVol[vn] || strings.ContainsAny(vn, "/\\\x00\r\n") {
			continue
		}
		seenVol[vn] = true
		key := strings.TrimSpace(raw.Key)
		if key == "" || seenKey[key] || strings.ContainsAny(key, ":/\\\x00\r\n ") {
			for n := i; ; n++ {
				cand := fmt.Sprintf("v%d", n)
				if !seenKey[cand] {
					key = cand
					break
				}
			}
		}
		seenKey[key] = true
		cleanSpecs = append(cleanSpecs, VolumeCleanSpec{Key: key, VolumeName: vn})
	}
	if len(cleanSpecs) == 0 {
		return ""
	}

	svcVolSeq := &yaml.Node{Kind: yaml.SequenceNode}
	topVolMap := &yaml.Node{Kind: yaml.MappingNode}
	for i, sp := range cleanSpecs {
		svcVolSeq.Content = append(svcVolSeq.Content, &yaml.Node{
			Kind:  yaml.ScalarNode,
			Value: fmt.Sprintf("%s:/v%d", sp.Key, i),
		})
		topVolMap.Content = append(topVolMap.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: sp.Key},
			&yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "name"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: sp.VolumeName},
				},
			},
		)
	}

	svcFields := []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "image"},
		{Kind: yaml.ScalarNode, Value: img},
	}
	if withNoopContainerOpts {
		svcFields = append(svcFields,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "command"},
			&yaml.Node{
				Kind:  yaml.SequenceNode,
				Style: yaml.FlowStyle,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "true"},
				},
			},
			&yaml.Node{Kind: yaml.ScalarNode, Value: "restart"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "no"},
			&yaml.Node{Kind: yaml.ScalarNode, Value: "network_mode"},
			&yaml.Node{Kind: yaml.ScalarNode, Value: "none"},
		)
	}
	svcFields = append(svcFields,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "volumes"},
		svcVolSeq,
	)

	root := &yaml.Node{
		Kind: yaml.MappingNode,
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "services"},
			{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "dkstore-volclean"},
					{
						Kind:    yaml.MappingNode,
						Content: svcFields,
					},
				},
			},
			{Kind: yaml.ScalarNode, Value: "volumes"},
			topVolMap,
		},
	}

	var sb strings.Builder
	enc := yaml.NewEncoder(&sb)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return ""
	}
	_ = enc.Close()
	return strings.TrimRight(sb.String(), "\n") + "\n"
}

// BuildStandaloneVolumeCleanYAML 构造仅用于精确删除指定命名数据卷的最小合法 Compose 配置（无需拉取镜像或创建容器）。
func BuildStandaloneVolumeCleanYAML(volumeNames []string) string {
	specs := make([]VolumeCleanSpec, 0, len(volumeNames))
	for i, vn := range volumeNames {
		specs = append(specs, VolumeCleanSpec{
			Key:        fmt.Sprintf("v%d", i),
			VolumeName: vn,
		})
	}
	return BuildVolumeCleanYAML("scratch", false, specs)
}

// BuildSelectiveProjectCleanYAML 在完整保留项目全部 services 与 networks 的前提下，将未被用户勾选的命名卷标记为 external: true，
// 并确保所有已勾选的命名卷均被服务挂载且处于非 external 状态，使 docker-compose down --volumes 精确只删除用户勾选的数据卷。
// 当原 YAML 已天然精确覆盖全部勾选卷且不含任何未勾选的非外部卷时，needsPatch 返回 false。
func BuildSelectiveProjectCleanYAML(
	origYAML []byte,
	projectName string,
	env map[string]string,
	selectedVolumes []string,
) (patched []byte, needsPatch bool) {
	selectedSet := make(map[string]bool, len(selectedVolumes))
	var orderedSelected []string
	for _, raw := range selectedVolumes {
		vn := strings.TrimSpace(raw)
		if vn != "" && !selectedSet[vn] && !strings.ContainsAny(vn, "/\\\x00\r\n") {
			selectedSet[vn] = true
			orderedSelected = append(orderedSelected, vn)
		}
	}
	if len(orderedSelected) == 0 {
		return origYAML, false
	}

	vols, _, effProj := ParseComposeDeclaredResources(origYAML, "", projectName, env)
	projPrefix := NormalizeComposeProjectPrefix(effProj)
	if projPrefix == "" {
		projPrefix = strings.ToLower(effProj)
	}

	coveredSelected := make(map[string]bool)
	hasUnselectedNonExternal := false
	hasSelectedExternalOrUnmounted := false
	for _, v := range vols {
		if selectedSet[v.VolumeName] {
			coveredSelected[v.VolumeName] = true
			if v.External || len(v.Services) == 0 {
				hasSelectedExternalOrUnmounted = true
			}
		} else if !v.External {
			hasUnselectedNonExternal = true
		}
	}
	allSelectedCovered := len(coveredSelected) == len(orderedSelected)
	if allSelectedCovered && !hasUnselectedNonExternal && !hasSelectedExternalOrUnmounted {
		return origYAML, false
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(origYAML, &doc); err != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return []byte(BuildStandaloneVolumeCleanYAML(orderedSelected)), true
	}
	top := doc.Content[0]

	var rawDoc struct {
		Volumes map[string]any `yaml:"volumes"`
	}
	_ = yaml.Unmarshal(origYAML, &rawDoc)

	var svcsNode, volsNode *yaml.Node
	for i := 0; i+1 < len(top.Content); i += 2 {
		switch top.Content[i].Value {
		case "services":
			svcsNode = top.Content[i+1]
		case "volumes":
			volsNode = top.Content[i+1]
		}
	}
	if svcsNode == nil || svcsNode.Kind != yaml.MappingNode {
		return []byte(BuildStandaloneVolumeCleanYAML(orderedSelected)), true
	}
	if volsNode == nil {
		volsNode = &yaml.Node{Kind: yaml.MappingNode}
		top.Content = append(top.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "volumes"},
			volsNode,
		)
	} else if volsNode.Kind != yaml.MappingNode {
		volsNode.Kind = yaml.MappingNode
		volsNode.Tag = ""
		volsNode.Value = ""
		volsNode.Content = nil
	}

	// 记录哪些顶层卷键已在原 services 中被挂载，以及已有的顶层卷键集合
	mountedByKey := make(map[string]bool)
	for _, v := range vols {
		if v.Key != "" && len(v.Services) > 0 {
			mountedByKey[v.Key] = true
		}
	}

	topDeclaredKeys := make(map[string]bool)
	selectedTopKeyByVolName := make(map[string]string)
	handledSelected := make(map[string]bool)
	for i := 0; i+1 < len(volsNode.Content); i += 2 {
		volKey := strings.TrimSpace(volsNode.Content[i].Value)
		if volKey == "" {
			continue
		}
		topDeclaredKeys[volKey] = true
		meta := parseComposeTopVolMeta(rawDoc.Volumes[volKey], env)
		actualName := resolveComposeVolumeName(volKey, meta, projPrefix)
		// 兼容项目名大小写未折合的容器卷名（仅对默认前缀命名且非外部卷生效）
		if !selectedSet[actualName] && meta.customName == "" && !meta.external && strings.TrimSpace(projectName) != "" {
			alt := strings.TrimSpace(projectName) + "_" + volKey
			if selectedSet[alt] {
				actualName = alt
			}
		}

		if selectedSet[actualName] {
			volsNode.Content[i+1] = &yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "name"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: actualName},
				},
			}
			selectedTopKeyByVolName[actualName] = volKey
			if mountedByKey[volKey] {
				handledSelected[actualName] = true
			}
		} else {
			volsNode.Content[i+1] = &yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "external"},
					{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
					{Kind: yaml.ScalarNode, Value: "name"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: actualName},
				},
			}
		}
	}

	// 补全仅在 services 中隐式引用、未在顶层 volumes: 声明的命名卷：
	// 未勾选的显式标为 external: true 防止 down --volumes 误删或报错，已勾选的补全非 external 声明。
	for _, v := range vols {
		if v.Key == "" || topDeclaredKeys[v.Key] {
			continue
		}
		topDeclaredKeys[v.Key] = true
		actualName := v.VolumeName
		if !selectedSet[actualName] && strings.TrimSpace(projectName) != "" {
			alt := strings.TrimSpace(projectName) + "_" + v.Key
			if selectedSet[alt] {
				actualName = alt
			}
		}
		if selectedSet[actualName] {
			volsNode.Content = append(volsNode.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: v.Key},
				&yaml.Node{
					Kind: yaml.MappingNode,
					Content: []*yaml.Node{
						{Kind: yaml.ScalarNode, Value: "name"},
						{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: actualName},
					},
				},
			)
			selectedTopKeyByVolName[actualName] = v.Key
			if mountedByKey[v.Key] {
				handledSelected[actualName] = true
			}
		} else {
			volsNode.Content = append(volsNode.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: v.Key},
				&yaml.Node{
					Kind: yaml.MappingNode,
					Content: []*yaml.Node{
						{Kind: yaml.ScalarNode, Value: "external"},
						{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
						{Kind: yaml.ScalarNode, Value: "name"},
						{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: actualName},
					},
				},
			)
		}
	}

	// 对尚未被现有服务挂载的已勾选卷，追加一个仅用于 down --volumes 识别的占位服务引用
	var extraSeq []*yaml.Node
	extraIdx := 0
	for _, vn := range orderedSelected {
		if handledSelected[vn] {
			continue
		}
		if existingKey, ok := selectedTopKeyByVolName[vn]; ok {
			extraSeq = append(extraSeq, &yaml.Node{
				Kind:  yaml.ScalarNode,
				Value: fmt.Sprintf("%s:/dkstore_vc_%d", existingKey, extraIdx),
			})
			extraIdx++
			continue
		}
		key := fmt.Sprintf("dkstore_vc_%d", extraIdx)
		for topDeclaredKeys[key] {
			extraIdx++
			key = fmt.Sprintf("dkstore_vc_%d", extraIdx)
		}
		extraIdx++
		topDeclaredKeys[key] = true
		extraSeq = append(extraSeq, &yaml.Node{
			Kind:  yaml.ScalarNode,
			Value: fmt.Sprintf("%s:/%s", key, key),
		})
		volsNode.Content = append(volsNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: key},
			&yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "name"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: vn},
				},
			},
		)
	}
	if len(extraSeq) > 0 {
		svcsNode.Content = append(svcsNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "dkstore-volclean-helper"},
			&yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "image"},
					{Kind: yaml.ScalarNode, Value: "scratch"},
					{Kind: yaml.ScalarNode, Value: "volumes"},
					{Kind: yaml.SequenceNode, Content: extraSeq},
				},
			},
		)
	}

	var sb strings.Builder
	enc := yaml.NewEncoder(&sb)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return origYAML, false
	}
	_ = enc.Close()
	return []byte(strings.TrimRight(sb.String(), "\n") + "\n"), true
}

// ExternalMountRef 描述其他存活或已停止容器/项目正在占用的路径与命名卷集合。
type ExternalMountRef struct {
	Label     string
	HostPaths []string
	Volumes   []string
}

// FormatReferencerLabel 生成可读的引用方标识（如 "proj / db" 或独立容器名）。
func FormatReferencerLabel(projName, svcName, containerName string) string {
	return formatReferencerLabel(projName, svcName, containerName)
}

// ApplyMountReferenceProtection 将被其他容器或项目引用的路径/数据卷统一标记为受保护（referenced_by_containers）。
func ApplyMountReferenceProtection(files []platform.DeleteFileItem, refs []ExternalMountRef) {
	if len(files) == 0 || len(refs) == 0 {
		return
	}
	internal := make([]externalMountRef, 0, len(refs))
	for _, r := range refs {
		internal = append(internal, externalMountRef{
			label:     r.Label,
			hostPaths: r.HostPaths,
			volumes:   r.Volumes,
		})
	}
	applyMountReferenceProtection(files, internal)
}

// SortDeleteFileItems 对待删除关联项按“可清理在前、受保护在后，项目目录 -> 数据卷 -> 挂载目录”稳定排序。
func SortDeleteFileItems(files []platform.DeleteFileItem) {
	sortDeleteFileItems(files)
}

// DedupHostPathsForRemoval 去重并剔除已被所选父目录包含的子路径。
func DedupHostPathsForRemoval(rawPaths []string) []string {
	return dedupHostPathsForRemoval(rawPaths)
}
