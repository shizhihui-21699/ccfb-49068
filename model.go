package main

import (
	"fmt"
	"time"
)

// 护理等级 / 床位收费档。
// 数字越大，护理需求越强、收费档越高：
//
//	1 = 自理（三级护理）
//	2 = 半失能（二级护理）
//	3 = 失能（一级护理）
//
// 匹配的基础口径（题述规则）：老人护理等级 >= 空床收费档对应等级，
// 否则视为“护理等级够不上收费档”，跳过但保留原位次。
const (
	CareSelf = 1
	CareSemi = 2
	CareFull = 3
)

// 老人申请状态。
const (
	ElderWaiting    = "waiting"    // 轮候中（在普通轮候队列里）
	ElderYielded    = "yielded"    // 主动让位后退出轮候（可在半年内重新申请）
	ElderAdmitted   = "admitted"   // 已入住
	ElderDischarged = "discharged" // 出院/离院
	ElderDeceased   = "deceased"   // 病故
)

// 床位状态。
const (
	BedVacant      = "vacant"      // 空床
	BedOccupied    = "occupied"    // 在住
	BedMaintenance = "maintenance" // 维修/暂停使用
)

// 让位链状态。
const (
	ChainActive    = "active"    // 链进行中，当前链尾持权
	ChainFulfilled = "fulfilled" // 链权已用于分配床位
	ChainDissolved = "dissolved" // 链断裂终止（如病故无人承接），名额回普通队列
)

// 院长可配置的放宽顺序。
const (
	OrderCareFirst   = "care_first"   // 空床久无人合适：先放宽护理等级，再放宽登记年限
	OrderTenureFirst = "tenure_first" // 先放宽登记年限门槛，再放宽护理等级
)

// 让位链上有人病故时的院方处理策略（院长可在策略页选择）。
const (
	DeathRevert   = "revert_nearest_living" // 回退到链上最近的在世节点承接，锚定位次不变
	DeathDissolve = "dissolve_to_queue"     // 链立即终止，名额回归普通轮候队列
)

// 业务规则常量（题述硬性规则）。
const (
	// YieldResetWindowDays：主动让位后半年（180 天）内重新申请，按新登记日重排。
	YieldResetWindowDays = 180
	// SiblingTenureDays：让位给兄弟姐妹时，受让人须已在轮候名单且登记满一年。
	SiblingTenureDays = 365
)

// Elder 一位老人及其轮候申请。
type Elder struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Gender         string `json:"gender"`
	Age            int    `json:"age"`
	CareLevel      int    `json:"care_level"`
	Phone          string `json:"phone,omitempty"`
	FamilyName     string `json:"family_name,omitempty"`
	FamilyRelation string `json:"family_relation,omitempty"`
	// RegisteredAt 是当前参与排序的登记日。主动让位后半年内重新申请时，
	// 该日期被重置为重新申请日（按新登记日重排）。
	RegisteredAt time.Time `json:"registered_at"`
	// FirstRegisteredAt 是首次登记日，仅用于展示/稳定排序。
	FirstRegisteredAt time.Time  `json:"first_registered_at"`
	LastYieldedAt     *time.Time `json:"last_yielded_at,omitempty"`
	ReapplyCount      int        `json:"reapply_count"`
	Status            string     `json:"status"`
	AdmittedBedID     string     `json:"admitted_bed_id,omitempty"`
	DiedAt            *time.Time `json:"died_at,omitempty"`
	// ChainID 非空表示该老人当前是某条活跃让位链的持权人（链尾），
	// 普通扫描会跳过他，改走让位链分配通道，避免一个名额两条通道重复分配。
	ChainID   string    `json:"chain_id,omitempty"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Bed 一张床位。
type Bed struct {
	ID         string     `json:"id"`
	Code       string     `json:"code"`        // 床位号，如 3号楼-301-1
	Room       string     `json:"room"`        // 房间/房型
	Tier       int        `json:"tier"`        // 收费档（1..3，对应护理等级档）
	FeeMonthly int        `json:"fee_monthly"` // 月收费（元）
	Status     string     `json:"status"`
	OccupantID string     `json:"occupant_id,omitempty"`
	VacatedAt  *time.Time `json:"vacated_at,omitempty"` // 最近一次空出时间
	CreatedAt  time.Time  `json:"created_at"`
}

// ChainMember 让位链上的一个节点（发起人 + 各任受让人）。
type ChainMember struct {
	ElderID        string     `json:"elder_id"`
	Name           string     `json:"name"`
	Role           string     `json:"role"`                       // 发起人 / 第一受让人 / 第二受让人 ...
	RelationToPrev string     `json:"relation_to_prev,omitempty"` // 与上一节点的亲属关系
	JoinedAt       time.Time  `json:"joined_at"`
	Alive          bool       `json:"alive"`
	DiedAt         *time.Time `json:"died_at,omitempty"`
}

// ChainDeathRecord 一次链上病故处理的位次计算记录（供审计与家属说明）。
type ChainDeathRecord struct {
	At           time.Time `json:"at"`
	ElderID      string    `json:"elder_id"`
	ElderName    string    `json:"elder_name"`
	DeceasedRole string    `json:"deceased_role"`
	Policy       string    `json:"policy"`
	OldHolderID  string    `json:"old_holder_id"`
	NewHolderID  string    `json:"new_holder_id,omitempty"`
	Result       string    `json:"result"` // reverted | unchanged | dissolved
	Message      string    `json:"message"`
}

// YieldChain 一条让位链：发起人把自己的轮候位次主张让给兄弟姐妹，
// 受让人可继续向下传递；整条链的优先级始终锚定发起人的登记日与快照位次。
type YieldChain struct {
	ID                 string             `json:"id"`
	AnchorElderID      string             `json:"anchor_elder_id"`
	AnchorName         string             `json:"anchor_name"`
	AnchorRegisteredAt time.Time          `json:"anchor_registered_at"`
	AnchorPosition     int                `json:"anchor_position"`
	Members            []ChainMember      `json:"members"`
	HolderElderID      string             `json:"holder_elder_id"`
	Status             string             `json:"status"`
	CreatedAt          time.Time          `json:"created_at"`
	ResolvedAt         *time.Time         `json:"resolved_at,omitempty"`
	ResolutionNote     string             `json:"resolution_note,omitempty"`
	DeathRecords       []ChainDeathRecord `json:"death_records"`
}

// Event 审计事件（所有关键操作留痕，用于向家属解释“为什么是他”）。
type Event struct {
	Seq    int64          `json:"seq"`
	At     time.Time      `json:"at"`
	Type   string         `json:"type"`
	Title  string         `json:"title"`
	Detail string         `json:"detail,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
}

// Policy 院方匹配策略（取舍由院长决定，系统不写死）。
type Policy struct {
	// RelaxOrder：空床久无人合适时，两个放宽轴的先后。
	RelaxOrder string `json:"relax_order"`
	// StallThresholdDays：空床空置超过该天数即判定“久无人合适”。
	StallThresholdDays int `json:"stall_threshold_days"`
	// StrictMinTenureDays：现行严格匹配下，候选老人的最低登记天数门槛
	// （登记年限轴的严格档；放宽阶梯按 基数 → 约一半 → 0 逐级下调）。
	StrictMinTenureDays int `json:"strict_min_tenure_days"`
	// ChainDeathPolicy：让位链上有人病故后的位次处理规则。
	ChainDeathPolicy string `json:"chain_death_policy"`
}

// State 持久化的全部状态。
type State struct {
	Counters map[string]int `json:"counters"`
	EventSeq int64          `json:"event_seq"`
	Policy   Policy         `json:"policy"`
	Elders   []*Elder       `json:"elders"`
	Beds     []*Bed         `json:"beds"`
	Chains   []*YieldChain  `json:"chains"`
	Events   []*Event       `json:"events"`
}

// DefaultPolicy 种子数据采用的院方策略（院长可在策略页修改）。
func DefaultPolicy() Policy {
	return Policy{
		RelaxOrder:          OrderCareFirst,
		StallThresholdDays:  30,
		StrictMinTenureDays: SiblingTenureDays, // 严格档：登记满一年
		ChainDeathPolicy:    DeathRevert,
	}
}

// CareLabel 护理等级中文标签。
func CareLabel(level int) string {
	switch level {
	case CareSelf:
		return "1级 · 自理"
	case CareSemi:
		return "2级 · 半失能"
	case CareFull:
		return "3级 · 失能"
	default:
		return fmt.Sprintf("%d级", level)
	}
}

// CareShort 短标签。
func CareShort(level int) string {
	switch level {
	case CareSelf:
		return "1级（自理）"
	case CareSemi:
		return "2级（半失能）"
	case CareFull:
		return "3级（失能）"
	default:
		return fmt.Sprintf("%d级", level)
	}
}

// StatusLabel 老人状态中文。
func ElderStatusLabel(s string) string {
	switch s {
	case ElderWaiting:
		return "轮候中"
	case ElderYielded:
		return "已让位退出"
	case ElderAdmitted:
		return "已入住"
	case ElderDischarged:
		return "已出院"
	case ElderDeceased:
		return "病故"
	default:
		return s
	}
}

// BedStatusLabel 床位状态中文。
func BedStatusLabel(s string) string {
	switch s {
	case BedVacant:
		return "空床"
	case BedOccupied:
		return "在住"
	case BedMaintenance:
		return "维护中"
	default:
		return s
	}
}

// ChainStatusLabel 链状态中文。
func ChainStatusLabel(s string) string {
	switch s {
	case ChainActive:
		return "进行中"
	case ChainFulfilled:
		return "已履行"
	case ChainDissolved:
		return "已终止"
	default:
		return s
	}
}

// ChineseOrdinal 把序号转成中文序数（1->一），用于链节点角色名。
func ChineseOrdinal(n int) string {
	digits := []string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九", "十"}
	if n >= 0 && n < len(digits) {
		return digits[n]
	}
	return fmt.Sprintf("%d", n)
}
