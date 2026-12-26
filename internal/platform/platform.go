// Package platform 定义被管理平台适配器的公共接口与模型（实施文档 §2.2）。
//
// 每种被管理平台（原生 Docker、群晖 Container Manager……）实现 Adapter；
// 核心只依赖本包，不感知具体平台，从而保证“安装位置与管理范围解耦”。
package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

// SourceKind 标识应用的部署来源。
type SourceKind string

const (
	SourceStandalone    SourceKind = "standalone"     // 独立容器
	SourceCompose       SourceKind = "compose"        // 普通 Compose 项目
	SourceDSMProject    SourceKind = "dsm_project"    // 群晖 Container Manager 原生项目
	SourceVendorManaged SourceKind = "vendor_managed" // 厂商套件管理的容器
)

// Adapter 是被管理平台适配器。
type Adapter interface {
	Kind() string
	Probe(ctx context.Context) (*HostInfo, error)
	ListApps(ctx context.Context) ([]App, error)
	GetProjectCompose(ctx context.Context, project *ProjectInfo) (string, error)
	UpdateProjectCompose(ctx context.Context, appName string, project *ProjectInfo, newYAML string, onProgress func(PullProgress)) error
	Close() error
}

// UpdateCapableAdapter 扩展 Adapter，提供镜像分层拉取、冲突检测与单服务安全重建能力（立项文档 §7 / §8 / §9）。
type UpdateCapableAdapter interface {
	Adapter
	UpdateService(ctx context.Context, req UpdateRequest, onProgress func(PullProgress)) (*UpdateResult, error)
	HasLocalImage(ctx context.Context, imageIDOrRef string) bool
}

// LocalMeta 描述项目或容器的本地自定义信息（备注名、标签、访问入口与备注）。
type LocalMeta struct {
	Alias      string   `json:"alias,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	AccessMode string   `json:"accessMode,omitempty"` // auto | custom | none
	Scheme     string   `json:"scheme,omitempty"`     // "" | http | https
	FixedPort  string   `json:"fixedPort,omitempty"`
	CustomURL  string   `json:"customUrl,omitempty"`
	Note       string   `json:"note,omitempty"`
}

// ContainerRuntimeStat 描述单个容器的实时运行状态与资源占用。
type ContainerRuntimeStat struct {
	ID             string        `json:"id"`
	MetaKey        string        `json:"metaKey,omitempty"`
	ServiceKey     string        `json:"serviceKey,omitempty"`
	Name           string        `json:"name"`
	Service        string        `json:"service,omitempty"`
	Image          string        `json:"image"`
	CurrentVersion string        `json:"currentVersion,omitempty"`
	IsStateful     bool          `json:"isStateful,omitempty"`
	Uncomparable   bool          `json:"uncomparable,omitempty"`
	PolicyMode     string        `json:"policyMode,omitempty"`
	PolicyPrefix   string        `json:"policyPrefix,omitempty"`
	IconURL        string        `json:"iconUrl,omitempty"`
	CustomIcon     string        `json:"-"`
	State               string        `json:"state"`                         // running | exited | stopped | restarting | paused
	Health              string        `json:"health,omitempty"`              // healthy | unhealthy | starting | ""
	HealthFailingStreak int           `json:"healthFailingStreak,omitempty"` // unhealthy 时的连续探活失败次数
	HealthExitCode      *int          `json:"healthExitCode,omitempty"`      // unhealthy 时最近一次失败探活退出码
	HealthLog           string        `json:"healthLog,omitempty"`           // unhealthy 时最近一次探活输出单行摘要
	Uptime              string        `json:"uptime,omitempty"`              // 如 "Up 3 days" 或基于 StartedAt 计算的时长秒数
	StartedAt      int64         `json:"startedAt,omitempty"`
	CPUPercent     float64       `json:"cpuPercent"` // 0-100+ 百分比（保留 1-2 位小数）
	MemUsage       int64         `json:"memUsage"`   // 字节数
	MemLimit       int64         `json:"memLimit"`   // 字节数
	Ports          []PortBinding `json:"ports,omitempty"`
	Meta           *LocalMeta    `json:"meta,omitempty"`
}

// AppRuntimeTree 描述应用（多容器项目或独立容器）的树状实时运行状态。
type AppRuntimeTree struct {
	Key          string                 `json:"key"`
	HostID       string                 `json:"hostId"`
	HostName     string                 `json:"hostName"`
	HostAddress  string                 `json:"hostAddress,omitempty"`
	Name         string                 `json:"name"`
	WorkingDir   string                 `json:"-"`
	IconURL      string                 `json:"iconUrl,omitempty"`
	Source       SourceKind             `json:"source"`
	RunningCount int                    `json:"runningCount"`
	TotalCount   int                    `json:"totalCount"`
	CPUPercent   float64                `json:"cpuPercent"`
	MemUsage     int64                  `json:"memUsage"`
	StatsReady   bool                   `json:"statsReady"`
	Meta         *LocalMeta             `json:"meta,omitempty"`
	Containers   []ContainerRuntimeStat `json:"containers"`
}

// RuntimeStatAdapter 扩展 Adapter，提供容器树状实时运行状态采集。
type RuntimeStatAdapter interface {
	Adapter
	ListRuntimeApps(ctx context.Context) ([]AppRuntimeTree, error)
}

// RuntimeStatOptionsAdapter 扩展 RuntimeStatAdapter，支持按需跳过资源占用采样以秒级返回容器列表。
type RuntimeStatOptionsAdapter interface {
	RuntimeStatAdapter
	ListRuntimeAppsWithOptions(ctx context.Context, withStats bool) ([]AppRuntimeTree, error)
}

// DiskStat 描述单个有效数据存储卷或挂载点的容量状态。
type DiskStat struct {
	Mount      string `json:"mount"`
	Label      string `json:"label,omitempty"`
	Filesystem string `json:"filesystem,omitempty"`
	TotalBytes int64  `json:"totalBytes"`
	FreeBytes  int64  `json:"freeBytes"`
	UsedBytes  int64  `json:"usedBytes"`
}

// HostRuntimeStat 描述单台设备的实时系统资源占用（CPU、物理内存与有效存储空间列表）。
type HostRuntimeStat struct {
	HostID        string     `json:"hostId"`
	Online        bool       `json:"online"`
	CPUPercent    float64    `json:"cpuPercent"`
	CPUCores      int        `json:"cpuCores,omitempty"`
	MemUsedBytes  int64      `json:"memUsedBytes"`
	MemTotalBytes int64      `json:"memTotalBytes"`
	Disks         []DiskStat `json:"disks,omitempty"`
	Info          *HostInfo  `json:"info,omitempty"`
	SampledAt     int64      `json:"sampledAt,omitempty"`
}

// HostMetricsAdapter 扩展 Adapter，提供宿主机真实 CPU、内存与存储空间采集能力。
type HostMetricsAdapter interface {
	Adapter
	CollectHostMetrics(ctx context.Context) (*HostRuntimeStat, error)
}

// LayerProgress 描述单个镜像层的实时下载/解压状态与进度（附录 E.1）。
type LayerProgress struct {
	ID        string `json:"id"`
	Status    string `json:"status"`              // waiting | downloading | downloaded | extracting | done
	Current   int64  `json:"current"`
	Total     int64  `json:"total"`
	SizeBytes int64  `json:"sizeBytes,omitempty"` // 该层固有压缩包大小（含本地复用层，供前端稳定分档分配格宽）
	Percent   int    `json:"percent"`             // 0-100
	Cached    bool   `json:"cached,omitempty"`    // true 表示本地已存在直接复用
}

// PullProgress 描述更新执行中的实时进度（分层下载字节数/总字节数/百分比、逐层详情与原始终端流，立项文档 §7.3 / 附录 E）。
type PullProgress struct {
	Phase           string          `json:"phase"`              // precheck | pulling | recreating | verifying | done
	StatusText      string          `json:"statusText"`         // 阶段可读描述
	TotalLayers     int             `json:"totalLayers"`        // 已知镜像层总数
	CompletedLayers int             `json:"completedLayers"`    // 已完成层数
	DownloadedBytes int64           `json:"downloadedBytes"`         // 已下载字节数
	TotalBytes      int64           `json:"totalBytes"`              // 已知总字节数
	MaxLayerBytes   int64           `json:"maxLayerBytes,omitempty"` // 当前镜像（含预读字典）最大单层压缩字节数
	Percent         int             `json:"percent"`                 // 0-100（单调递增）
	Layers          []LayerProgress `json:"layers,omitempty"`        // 各镜像层实时状态
	PendingLayers   []LayerProgress `json:"-"`                       // 已跨过硬门槛但仍在短注册窗口内待齐的分层快照（供进度跟踪器静默兜底）
	LogChunk        string          `json:"logChunk,omitempty"`      // 原始终端增量输出（供 @xterm/xterm 实时渲染）
}

// EnvVar 表示独立容器的单个环境变量键值对。
type EnvVar struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// PortBinding 表示独立容器的单条端口映射规则。
type PortBinding struct {
	HostIP        string `json:"hostIp,omitempty"`
	HostPort      string `json:"hostPort"`
	ContainerPort string `json:"containerPort"`
	Protocol      string `json:"protocol"` // tcp | udp
}

// UnmarshalJSON 兼容前端传入字符串端口（"8080"）或数字端口（8080）。
func (p *PortBinding) UnmarshalJSON(data []byte) error {
	var raw struct {
		HostIP        string          `json:"hostIp"`
		HostPort      json.RawMessage `json:"hostPort"`
		ContainerPort json.RawMessage `json:"containerPort"`
		Protocol      string          `json:"protocol"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.HostIP = strings.TrimSpace(raw.HostIP)
	p.HostPort = decodeFlexPort(raw.HostPort)
	p.ContainerPort = decodeFlexPort(raw.ContainerPort)
	proto := strings.ToLower(strings.TrimSpace(raw.Protocol))
	if proto == "" {
		proto = "tcp"
	}
	p.Protocol = proto
	return nil
}

func decodeFlexPort(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		if n <= 0 {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	return strings.Trim(string(raw), `" `)
}

// VolumeBinding 表示独立容器的挂载目录映射。
type VolumeBinding struct {
	HostPath      string `json:"hostPath"`
	ContainerPath string `json:"containerPath"`
	Mode          string `json:"mode,omitempty"` // rw | ro
}

// DeviceBinding 表示容器的硬件设备直通映射（如 /dev/dri:/dev/dri）。
type DeviceBinding struct {
	HostPath      string `json:"hostPath"`
	ContainerPath string `json:"containerPath"`
	Permissions   string `json:"permissions,omitempty"` // 缺省为 rwm
}

// StandaloneConfig 描述非 YAML 独立容器的当前运行参数（附录 E.4）。
type StandaloneConfig struct {
	Editable      bool            `json:"editable"`
	Reason        string          `json:"reason,omitempty"`
	ContainerName string          `json:"containerName,omitempty"`
	ImageRef      string          `json:"imageRef"`
	NetworkMode   string          `json:"networkMode,omitempty"`
	RestartPolicy string          `json:"restartPolicy,omitempty"`
	User          string          `json:"user,omitempty"`
	Privileged    bool            `json:"privileged,omitempty"`
	CapAdd        []string        `json:"capAdd,omitempty"`
	Hostname      string          `json:"hostname,omitempty"`
	ExtraHosts    []string        `json:"extraHosts,omitempty"`
	Cmd           []string        `json:"cmd,omitempty"`
	Env           []EnvVar        `json:"env"`
	Ports         []PortBinding   `json:"ports"`
	Volumes       []VolumeBinding `json:"volumes"`
	Devices       []DeviceBinding `json:"devices,omitempty"`
}

// StandaloneUpdateRequest 是对独立容器执行镜像切换并同步更新运行配置的输入参数（附录 E.4）。
type StandaloneUpdateRequest struct {
	AppName         string
	ServiceName     string
	ExpectedImageID string
	OldImageRef     string
	TargetImageRef  string
	LocalImageOnly  bool
	LocalImageID    string
	RegistryAuthB64 string
	MirrorAuths     map[string]string
	LayerSizes      map[string]int64
	MirrorPairs     []MirrorPair
	StartAfter      *bool
	Env             []EnvVar
	Ports           []PortBinding
	Volumes         *[]VolumeBinding
	Devices         *[]DeviceBinding
	NetworkMode     *string
	RestartPolicy   *string
	User            *string
	Privileged      *bool
	CapAdd          *[]string
	Hostname        *string
	ExtraHosts      *[]string
	Cmd             *[]string
}

// StandaloneConfigAdapter 扩展 Adapter，提供无 YAML 独立容器的配置读取与带配置回滚保护的重建能力（附录 E.4）。
type StandaloneConfigAdapter interface {
	Adapter
	GetStandaloneConfig(ctx context.Context, appName, serviceName string) (*StandaloneConfig, error)
	UpdateStandaloneConfig(ctx context.Context, req StandaloneUpdateRequest, onProgress func(PullProgress)) (*UpdateResult, error)
}

// DeleteFileKind 标识可随应用清理的关联文件或卷类型。
type DeleteFileKind string

const (
	DeleteFileProjectDir DeleteFileKind = "project_dir" // Compose 项目配置目录或配置文件
	DeleteFileVolume     DeleteFileKind = "volume"      // Docker 命名或匿名数据卷
	DeleteFileBindMount  DeleteFileKind = "bind_mount"  // 宿主机挂载目录或文件
)

// DeleteFileItem 描述单个关联路径或数据卷项。
type DeleteFileItem struct {
	ID            string         `json:"id"`
	Kind          DeleteFileKind `json:"kind"`
	Path          string         `json:"path"`
	Target        string         `json:"target,omitempty"`
	DefaultSelect bool           `json:"defaultSelect"`
	Protected     bool           `json:"protected"`
	Reason        string         `json:"reason,omitempty"` // system_protected | external_bind | readonly_bind | dsm_api_host_path_unsupported | referenced_by_containers
	ReferencedBy  []string       `json:"referencedBy,omitempty"`
}

// ComposeServicesRemovedError 表示新版 Compose 配置移除了原有服务但尚未获得用户确认。
type ComposeServicesRemovedError struct {
	RemovedServices []string `json:"removedServices"`
	AddedServices   []string `json:"addedServices,omitempty"`
}

func (e *ComposeServicesRemovedError) Error() string {
	return "compose configuration removes existing services: " + strings.Join(e.RemovedServices, ", ")
}

// ComposeUpdateOptions 控制整项目 Compose 配置更新时的服务移除确认、目标配置文件路径、环境文件与旧资源清理行为。
type ComposeUpdateOptions struct {
	ConfirmRemoveServices bool
	DeleteRemovedImages   bool
	DeleteRemovedFileIDs  []string
	LayerSizes            map[string]int64
	MirrorPairs           []MirrorPair
	RegistryAuths         map[string]string
	MirrorAuths           map[string]string
	StartAfter            *bool
	TargetComposePath     string
	EnvPath               string
	EnvContent            *string
}

// SuggestedComposeDir 表示可供文件夹选择器快捷跳转的宿主机目录。
type SuggestedComposeDir struct {
	Kind string `json:"kind"` // data_parent | opt | home
	Path string `json:"path"`
}

// ProjectComposeInspection 汇总 Compose 项目在打开「按配置更新」时的文件可读可写预检与内容结果。
type ProjectComposeInspection struct {
	ComposePath       string                `json:"composePath"`
	ProjectName       string                `json:"projectName"`
	Content           string                `json:"content"`
	EnvPath           string                `json:"envPath,omitempty"`
	EnvContent        string                `json:"envContent,omitempty"`
	PathMissing       bool                  `json:"pathMissing"`
	PathReadOnly      bool                  `json:"pathReadOnly"`
	OrigWritable      bool                  `json:"origWritable"`
	SuggestedDirs     []SuggestedComposeDir `json:"suggestedDirs,omitempty"`
	EffectiveServices []string              `json:"effectiveServices,omitempty"`
	ExtraFileServices []string              `json:"extraFileServices,omitempty"`
}

// ComposeDirEntry 描述文件夹选择器中单个子文件夹的容器占用与残留配置摘要。
type ComposeDirEntry struct {
	Name       string `json:"name"`
	InUseBy    string `json:"inUseBy,omitempty"`
	InUseState string `json:"inUseState,omitempty"` // running | stopped
	CanDelete  bool   `json:"canDelete"`
	HasCompose bool   `json:"hasCompose,omitempty"`
	HasEnv     bool   `json:"hasEnv,omitempty"`
}

// ComposeHostDirList 描述远程或本机文件夹浏览器的单级目录返回体。
type ComposeHostDirList struct {
	Path     string            `json:"path"`
	Dirs     []string          `json:"dirs"`
	Entries  []ComposeDirEntry `json:"entries,omitempty"`
	Writable bool              `json:"writable"`
	HomeDir  string            `json:"homeDir,omitempty"`
}

// ComposeDirCheckResult 描述用户在文件夹选择器点击「确定选择」或「清理目录」时的权限、归属与残留卷核验结果。
type ComposeDirCheckResult struct {
	TargetFile    string           `json:"targetFile"`
	Writable      bool             `json:"writable"`
	ExistKind     string           `json:"existKind"` // none | same | other_stopped | other_running | other_untracked
	Owner         string           `json:"owner,omitempty"`
	HasCompose    bool             `json:"hasCompose,omitempty"`
	HasEnv        bool             `json:"hasEnv,omitempty"`
	OrphanVolumes []DeleteFileItem `json:"orphanVolumes,omitempty"`
}

// HostDirCleanupAdapter 扩展 Adapter，提供闲置残留项目目录及其关联命名数据卷的安全清理能力。
type HostDirCleanupAdapter interface {
	Adapter
	CleanHostResidualDir(ctx context.Context, dirPath string, volumeNames []string) (*DeleteAppResult, error)
}

// ComposeLocationAdapter 扩展 Adapter，提供原配置文件缺失/无权时的反推预检、远端目录浏览、安全建目录与同名归属核验。
type ComposeLocationAdapter interface {
	Adapter
	InspectProjectComposeEdit(ctx context.Context, appName string, project *ProjectInfo) (*ProjectComposeInspection, error)
	ListComposeHostDirs(ctx context.Context, dirPath string) (*ComposeHostDirList, error)
	CreateComposeHostDir(ctx context.Context, parentDir, name string) (string, error)
	CheckComposeSaveDir(ctx context.Context, appName string, project *ProjectInfo, dirPath, subFolder string) (*ComposeDirCheckResult, error)
}

// ComposeServiceSetSummary 汇总 Compose 项目当前的生效服务名集合与附加覆盖文件保留服务名集合。
type ComposeServiceSetSummary struct {
	EffectiveServices []string `json:"effectiveServices"`
	ExtraFileServices []string `json:"extraFileServices,omitempty"`
}

// ComposeRemovalPreviewRequest 是预览新版 Compose 配置移除旧服务关联资源的参数。
type ComposeRemovalPreviewRequest struct {
	AppName         string
	Source          SourceKind
	Project         *ProjectInfo
	NewYAML         string
	EnvPath         string
	EnvContent      *string
	RemovedServices []string
}

// ComposeUpdateAdapter 扩展 Adapter，提供多文件生效服务核对、移除服务资源预览与受控清理的 Compose 更新能力。
type ComposeUpdateAdapter interface {
	Adapter
	InspectProjectComposeServices(ctx context.Context, project *ProjectInfo) (*ComposeServiceSetSummary, error)
	PreviewComposeServiceRemoval(ctx context.Context, req ComposeRemovalPreviewRequest) (*DeleteAppPreview, error)
	UpdateProjectComposeWithOptions(ctx context.Context, appName string, project *ProjectInfo, newYAML string, opts ComposeUpdateOptions, onProgress func(PullProgress)) error
}

// DeleteAppPreview 是删除容器或整项目前展示的关联资源预览。
type DeleteAppPreview struct {
	AppKey     string           `json:"appKey"`
	AppName    string           `json:"appName"`
	Source     SourceKind       `json:"source"`
	IsProject  bool             `json:"isProject"`
	Containers []string         `json:"containers"`
	Images     []string         `json:"images"`
	Files      []DeleteFileItem `json:"files"`
}

// DeleteAppRequest 是删除单个独立容器或整个项目的执行请求。
type DeleteAppRequest struct {
	AppKey       string
	AppName      string
	Source       SourceKind
	Project      *ProjectInfo
	DeleteImages bool
	FileIDs      []string
}

// DeleteFailedItem 记录单个未能完成清理的关联路径或数据卷项及失败原因。
type DeleteFailedItem struct {
	ID     string         `json:"id,omitempty"`
	Kind   DeleteFileKind `json:"kind"`
	Path   string         `json:"path"`
	Reason string         `json:"reason"`
}

// DeleteAppResult 汇总删除容器/项目及清理镜像、关联文件的执行结果。
type DeleteAppResult struct {
	RemovedContainers int                `json:"removedContainers"`
	RemovedImages     int                `json:"removedImages"`
	SkippedImages     []string           `json:"skippedImages,omitempty"`
	RemovedFiles      int                `json:"removedFiles"`
	FailedFiles       []DeleteFailedItem `json:"failedFiles,omitempty"`
	Warnings          []string           `json:"warnings,omitempty"`
}

// AppDeleteAdapter 扩展 Adapter，提供独立容器与整项目的删除预览及执行能力。
type AppDeleteAdapter interface {
	Adapter
	PreviewDeleteApp(ctx context.Context, appName string, source SourceKind, project *ProjectInfo) (*DeleteAppPreview, error)
	DeleteApp(ctx context.Context, req DeleteAppRequest) (*DeleteAppResult, error)
}

// UpdateRequest 是对单个服务执行升级或回退的输入参数。
type UpdateRequest struct {
	AppName          string
	ServiceName      string
	Source           SourceKind
	Project          *ProjectInfo
	ExpectedImageID  string           // 执行前容器中运行的 ImageID（用于检测外部并发修改冲突）
	OldImageRef      string           // 更新前声明的镜像引用
	TargetImageRef   string           // 目标镜像引用（如 nginx:1.27.4 或 ghcr.io/xxx:v1.2.0）
	TargetRepoDigest string            // 可选：目标镜像期望的远端 Manifest Digest（用于校验加速源是否滞后）
	RegistryAuthB64  string            // 可选的 Docker X-Registry-Auth 头
	MirrorAuths      map[string]string // 可选：按加速源域名匹配的付费加速站 X-Registry-Auth 头映射
	LayerSizes       map[string]int64  // 预读自镜像 Manifest 的各层真实压缩体积（key 为层摘要 hex 或前 12 位 ID）
	MirrorPairs      []MirrorPair      // 当前设备配置的镜像源配对（用于非底层原生覆盖的仓库代拉与诊断）
	StartAfter       *bool             // 可选：更新完成后是否启动容器（nil 表示保持原运行状态）
	LocalImageOnly   bool              // true 表示回退仅使用宿主机本地已存在的 LocalImageID，跳过远端联网拉取
	LocalImageID     string            // LocalImageOnly=true 时指定的宿主机本地历史镜像 ID
}

// StandaloneToComposeAdapter 扩展 Adapter，支持将已有独立单容器原位迁移为 Compose 项目（保留数据卷与目录并在失败时回退原单容器）。
type StandaloneToComposeAdapter interface {
	Adapter
	MigrateStandaloneToCompose(ctx context.Context, containerName string, req CreateProjectRequest, onProgress func(PullProgress)) (*UpdateResult, error)
}

// MirrorPair 表示「源仓库 -> 加速镜像网址列表」的一组配对配置。
type MirrorPair struct {
	Source string   `json:"source"`
	URLs   []string `json:"urls"`
}

// HostMirrorContainerItem 表示目标设备上已存在的容器及其所属源仓库与镜像路径，供镜像源测速抽检与指定验证使用。
type HostMirrorContainerItem struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Image  string `json:"image"`
}

// MirrorProbeCandidate 表示单个用于实测加速源拉取能力的候选镜像仓库路径与标签。
type MirrorProbeCandidate struct {
	RepoPath string
	Tag      string
}

// MirrorBasicAuth 描述单个加速镜像站的可选认证凭据。
type MirrorBasicAuth struct {
	Username string
	Password string
}

// MirrorProbeRequest 描述对一组加速镜像网址执行连通与真实镜像拉取验证的输入参数。
type MirrorProbeRequest struct {
	Source         string
	URLs           []string
	Candidates     []MirrorProbeCandidate
	HasSpecificApp bool
	MirrorAuths    map[string]MirrorBasicAuth
}

// MirrorTestItem 表示单个加速镜像网址在目标设备上的测速与镜像拉取验证结果。
type MirrorTestItem struct {
	URL         string `json:"url"`
	OK          bool   `json:"ok"`
	Status      string `json:"status"` // ok | basic_ok | restricted | not_found | dead
	LatencyMs   int64  `json:"latencyMs,omitempty"`
	TestedImage string `json:"testedImage,omitempty"`
	HTTPStatus  int    `json:"httpStatus,omitempty"`
	Error       string `json:"error,omitempty"`
}

// MirrorAdapter 扩展 Adapter，提供设备底层镜像加速源读取、写入与从目标设备发起的测速验证能力。
type MirrorAdapter interface {
	Adapter
	GetDockerHubMirrors(ctx context.Context) ([]string, error)
	ApplyMirrorPairs(ctx context.Context, pairs []MirrorPair) (restartsAllContainers bool, err error)
	TestMirrorURLs(ctx context.Context, req MirrorProbeRequest) ([]MirrorTestItem, error)
}

// UpdateResult 是单服务更新完成后的核验结果。
type UpdateResult struct {
	NewImageID     string   `json:"newImageId"`
	NewRepoDigest  string   `json:"newRepoDigest"`
	NewContainerID string   `json:"newContainerId"`
	ContainerState string   `json:"containerState"`
	HealthStatus   string   `json:"healthStatus,omitempty"` // healthy | starting | none
	ComposePath    string   `json:"composePath,omitempty"`
	ComposeSHA256  string   `json:"composeSha256,omitempty"`
	Logs           []string `json:"logs,omitempty"`
}

// UpdateError 携带标准化的错误码（如 external_conflict / vendor_managed_readonly / pull_failed / recreate_failed / verify_failed）。
type UpdateError struct {
	Code    string
	Message string
}

func (e *UpdateError) Error() string { return e.Message }

// HostInfo 是主机探测结果。
type HostInfo struct {
	OS              string       `json:"os"`
	Arch            string       `json:"arch"`
	Variant         string       `json:"variant,omitempty"`
	DockerVersion   string       `json:"dockerVersion"`
	PlatformVersion string       `json:"platformVersion,omitempty"`
	Capabilities    Capabilities `json:"capabilities"`
}

// Capabilities 是能力声明。更新相关字段第一阶段只探测、不执行。
type Capabilities struct {
	Discover            bool `json:"discover"`
	CheckUpdate         bool `json:"checkUpdate"`
	NativeProjects      bool `json:"nativeProjects"`
	PullImage           bool `json:"pullImage"`
	UpdateSingleService bool `json:"updateSingleService"`
	UpdateWholeProject  bool `json:"updateWholeProject"`
	NativeManagerSync   bool `json:"nativeManagerSync"`
	Rollback            bool `json:"rollback"`
}

// ProjectInfo 描述 Compose / DSM 项目来源。
type ProjectInfo struct {
	Name                string   `json:"name"`
	DSMProjectID        string   `json:"dsmProjectId,omitempty"`
	WorkingDir          string   `json:"workingDir,omitempty"`
	ConfigFiles         []string `json:"configFiles,omitempty"`
	EnvFiles            []string `json:"envFiles,omitempty"`
	SourceReadable      bool     `json:"sourceReadable"`
	MigratingStandalone bool     `json:"-"`
}

// App 是首页卡片单位：一个 Compose 项目或一个独立容器。
type App struct {
	Key      string       `json:"key"`
	Name     string       `json:"name"`
	Source   SourceKind   `json:"source"`
	Project  *ProjectInfo `json:"project,omitempty"`
	Services []Service    `json:"services"`
}

// Service 是 Compose 服务；独立容器视为只有一个 Service 的 App。
type Service struct {
	Key          string            `json:"key"`
	Name         string            `json:"name"`
	ContainerIDs []string          `json:"containerIds"`
	State        string            `json:"state"`
	ImageRef     string            `json:"imageRef"`
	ImageID      string            `json:"imageId"`
	RepoDigests  []string          `json:"repoDigests"`
	Labels       map[string]string `json:"labels,omitempty"`
	Ports        []PortBinding     `json:"ports,omitempty"`
}

// HostUserItem 表示目标机器上可用于容器 --user 指定的系统账号。
type HostUserItem struct {
	Name   string `json:"name"`
	UIDGID string `json:"uidGid"`
}

// HostCreateEnvInfo 汇总目标机器上已有的自定义 Docker 网络、命名数据卷、常见系统账号与目录快捷入口。
type HostCreateEnvInfo struct {
	CustomNetworks []string              `json:"customNetworks"`
	Volumes        []string              `json:"volumes"`
	Users          []HostUserItem        `json:"users"`
	SuggestedDirs  []SuggestedComposeDir `json:"suggestedDirs,omitempty"`
}

// PortCheckResult 返回目标机器端口占用检测结果（键为端口号或 "port/proto"，值为是否已被占用）。
type PortCheckResult struct {
	Occupied        map[string]bool `json:"occupied"`
	AllOccupiedTCP  []int           `json:"allOccupiedTcp,omitempty"`
	AllOccupiedUDP  []int           `json:"allOccupiedUdp,omitempty"`
	SelfExemptPorts []string        `json:"selfExemptPorts,omitempty"`
}

// DirCheckItem 描述目标机器上单个挂载文件夹或单文件路径的存在状态。
type DirCheckItem struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	IsFile bool   `json:"isFile,omitempty"`
}

// CreateProjectRequest 是新建 Compose 项目的输入参数。
type CreateProjectRequest struct {
	ProjectName      string
	ComposePath      string
	Content          string
	EnvPath          string
	EnvContent       *string
	CleanResiduals   bool
	CleanVolumeNames []string
	RegistryAuths    map[string]string
	MirrorAuths      map[string]string
	StartAfter       bool
	LayerSizes       map[string]int64
	MirrorPairs      []MirrorPair
}

// CreateStandaloneRequest 是新建独立单容器的输入参数。
type CreateStandaloneRequest struct {
	ContainerName   string
	ImageRef        string
	RegistryAuthB64 string
	MirrorAuths     map[string]string
	StartAfter      bool
	LayerSizes      map[string]int64
	MirrorPairs     []MirrorPair
	NetworkMode     string
	RestartPolicy   string
	User            string
	Privileged      bool
	CapAdd          []string
	Hostname        string
	ExtraHosts      []string
	Cmd             []string
	Env             []EnvVar
	Ports           []PortBinding
	Volumes         []VolumeBinding
	Devices         []DeviceBinding
}

// HostCreateInspectAdapter 扩展 Adapter，提供目标机器已有网络/卷/用户查询、端口占用检测与挂载目录检测/创建能力。
type HostCreateInspectAdapter interface {
	Adapter
	InspectCreateEnv(ctx context.Context) (*HostCreateEnvInfo, error)
	CheckHostPorts(ctx context.Context, candidatePorts []PortBinding, exemptContainerNames []string) (*PortCheckResult, error)
	CheckHostDirs(ctx context.Context, paths []string) ([]DirCheckItem, error)
	EnsureHostDir(ctx context.Context, dirPath string) error
}

// ContainerCreateAdapter 扩展 Adapter，提供新建 Compose 项目与新建独立单容器能力。
type ContainerCreateAdapter interface {
	Adapter
	CreateComposeProject(ctx context.Context, req CreateProjectRequest, onProgress func(PullProgress)) (*UpdateResult, error)
	CreateStandaloneContainer(ctx context.Context, req CreateStandaloneRequest, onProgress func(PullProgress)) (*UpdateResult, error)
}

// HostFileUploadAdapter 扩展 Adapter，支持在目标设备指定绝对路径读取与写入配置文件或用户上传文件（如 .env、令牌、证书等）。
type HostFileUploadAdapter interface {
	Adapter
	ReadHostFile(ctx context.Context, filePath string) ([]byte, error)
	WriteHostFile(ctx context.Context, filePath string, data []byte, mode uint32) error
}

// BackupContainerReconciler 是可选扩展接口：在目标主机无活跃更新任务时，清扫因异常中断遗留的 -dkstore-bak- 容器。
type BackupContainerReconciler interface {
	ReconcileBackupContainers(ctx context.Context) error
}

// BusyAwareBackupReconciler 允许在列表网络往返后与每次改名/删除前二次复核宿主忙碌状态，防止与并发更新撞车。
type BusyAwareBackupReconciler interface {
	ReconcileBackupContainersIfIdle(ctx context.Context, isBusy func() bool) error
}

// HealthProbeLogEntry 描述 Docker State.Health.Log 中的单条探活执行记录。
type HealthProbeLogEntry struct {
	ExitCode int    `json:"ExitCode"`
	Output   string `json:"Output"`
}

const maxHealthLogSummaryRunes = 240

// SanitizeHealthLog 清洗容器健康检查输出（剥离 ANSI 转义序列、合并换行与连续空白为单行，并按字符上限截断）。
func SanitizeHealthLog(raw string) string {
	if raw == "" {
		return ""
	}
	var clean strings.Builder
	clean.Grow(min(len(raw), 512))
	n := len(raw)
	for i := 0; i < n; {
		if raw[i] == 0x1b && i+1 < n && raw[i+1] == '[' {
			j := i + 2
			for j < n && (raw[j] < 0x40 || raw[j] > 0x7e) {
				j++
			}
			if j < n {
				j++
			}
			i = j
			continue
		}
		clean.WriteByte(raw[i])
		i++
	}

	var out []rune
	prevSpace := true
	for _, r := range clean.String() {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			if !prevSpace {
				out = append(out, ' ')
				prevSpace = true
			}
			continue
		}
		out = append(out, r)
		prevSpace = false
	}
	if len(out) > 0 && out[len(out)-1] == ' ' {
		out = out[:len(out)-1]
	}
	if len(out) > maxHealthLogSummaryRunes {
		return string(out[:maxHealthLogSummaryRunes]) + "…"
	}
	return string(out)
}

// ExtractUnhealthySummary 在容器处于 unhealthy 时提取连续失败次数、最近一次失败退出码与单行输出摘要。
func ExtractUnhealthySummary(status string, failingStreak int, logs []HealthProbeLogEntry) (streak int, exitCode *int, summary string) {
	if !strings.EqualFold(strings.TrimSpace(status), "unhealthy") {
		return 0, nil, ""
	}
	if failingStreak > 0 {
		streak = failingStreak
	}
	if len(logs) == 0 {
		return streak, nil, ""
	}
	chosenIdx := len(logs) - 1
	for i := len(logs) - 1; i >= 0; i-- {
		if logs[i].ExitCode != 0 {
			chosenIdx = i
			break
		}
	}
	code := logs[chosenIdx].ExitCode
	exitCode = &code
	summary = SanitizeHealthLog(logs[chosenIdx].Output)
	return streak, exitCode, summary
}
