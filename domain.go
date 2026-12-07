package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// 业务错误：handler 据此映射 HTTP 状态码。
var (
	ErrNotFound = errors.New("资源不存在")
	ErrConflict = errors.New("操作冲突")
)

// ---------- 基础工具 ----------

// nextID 生成带前缀的顺序 ID，如 E001 / B001 / C001。
func nextID(st *State, prefix string) string {
	if st.Counters == nil {
		st.Counters = map[string]int{}
	}
	st.Counters[prefix]++
	return fmt.Sprintf("%s%03d", prefix, st.Counters[prefix])
}

func addEvent(st *State, at time.Time, typ, title, detail string, data map[string]any) *Event {
	st.EventSeq++
	ev := &Event{Seq: st.EventSeq, At: at, Type: typ, Title: title, Detail: detail, Data: data}
	st.Events = append(st.Events, ev)
	return ev
}

func addHistoricalEvent(st *State, at time.Time, typ, title, detail string, data map[string]any) *Event {
	return addEvent(st, at, typ, title, detail, data)
}

func findElder(st *State, id string) *Elder {
	for _, e := range st.Elders {
		if e.ID == id {
			return e
		}
	}
	return nil
}

func findBed(st *State, id string) *Bed {
	for _, b := range st.Beds {
		if b.ID == id {
			return b
		}
	}
	return nil
}

func findChain(st *State, id string) *YieldChain {
	for _, c := range st.Chains {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func holderName(st *State, id string) string {
	if e := findElder(st, id); e != nil {
		return e.Name
	}
	return id
}

// cloneState 通过 JSON  round-trip 得到深拷贝，避免 handler 与后台读写共享指针。
func cloneState(in *State) *State {
	b, err := jsonMarshal(in)
	if err != nil {
		panic(err)
	}
	out := &State{}
	if err := jsonUnmarshal(b, out); err != nil {
		panic(err)
	}
	if out.Counters == nil {
		out.Counters = map[string]int{}
	}
	return out
}

// ---------- 队列排序与位次 ----------

// QueueOrder 返回普通轮候队列：仅含 status=waiting 的老人，
// 按“当前登记日”升序（同日按首次登记日、ID 稳定排序）。
//
// 关键口径：跳过（护理等级不符）只发生在匹配扫描过程中，
// 不会删除、重排或前移任何老人，因此被跳过者的位次天然保留。
func QueueOrder(st *State) []*Elder {
	list := make([]*Elder, 0, len(st.Elders))
	for _, e := range st.Elders {
		if e.Status == ElderWaiting {
			list = append(list, e)
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].RegisteredAt.Equal(list[j].RegisteredAt) {
			return list[i].RegisteredAt.Before(list[j].RegisteredAt)
		}
		if !list[i].FirstRegisteredAt.Equal(list[j].FirstRegisteredAt) {
			return list[i].FirstRegisteredAt.Before(list[j].FirstRegisteredAt)
		}
		return list[i].ID < list[j].ID
	})
	return list
}

// queuePosition 返回老人在当前普通队列中的 1-based 位次；不在队列返回 0。
func queuePosition(st *State, elderID string) int {
	for i, e := range QueueOrder(st) {
		if e.ID == elderID {
			return i + 1
		}
	}
	return 0
}

// ActiveHolderMap 返回当前活跃让位链的持权人 elderID -> chainID。
func ActiveHolderMap(st *State) map[string]string {
	m := map[string]string{}
	for _, ch := range st.Chains {
		if ch.Status == ChainActive && ch.HolderElderID != "" {
			m[ch.HolderElderID] = ch.ID
		}
	}
	return m
}

// isActiveChainMember 判断老人是否是某条进行中让位链的成员（含发起人/历史节点）。
func isActiveChainMember(st *State, elderID string) bool {
	for _, ch := range st.Chains {
		if ch.Status != ChainActive {
			continue
		}
		for _, m := range ch.Members {
			if m.ElderID == elderID {
				return true
			}
		}
	}
	return false
}

func clearHolderMarkers(st *State, ch *YieldChain) {
	for _, e := range st.Elders {
		if e.ChainID == ch.ID {
			e.ChainID = ""
		}
	}
}

// ---------- 匹配扫描 ----------

// ScanRow 扫描结果中的一行：某位老人在某次匹配中的判定与原因。
type ScanRow struct {
	Position    int    `json:"position"`
	ElderID     string `json:"elder_id"`
	Name        string `json:"name"`
	CareLevel   int    `json:"care_level"`
	TenureDays  int    `json:"tenure_days"`
	ChainHolder bool   `json:"chain_holder"`
	Decision    string `json:"decision"` // selected | skip_care | skip_tenure | skip_both | chain_hold | behind
	Reason      string `json:"reason"`
}

// ScanResult 一次床位匹配扫描的完整审计快照。
type ScanResult struct {
	BedID         string    `json:"bed_id"`
	CareRelax     int       `json:"care_relax"`
	MinTenureDays int       `json:"min_tenure_days"`
	StageLabel    string    `json:"stage_label"`
	Rows          []ScanRow `json:"rows"`
	SelectedID    string    `json:"selected_id,omitempty"`
	SelectedName  string    `json:"selected_name,omitempty"`
	ScannedAt     time.Time `json:"scanned_at"`
}

// RunScan 按给定放宽参数扫描床位候选。
//
//	careRelax=0 时执行题述基础规则：老人护理等级 >= 床位收费档；
//	careRelax>0 时护理门槛下调 careRelax 档（最低到 1 级）。
//	minTenureDays 是登记年限门槛（院长策略轴）。
//
// 扫描按队列位次逐人判定；第一个同时通过两道门槛者为 selected，
// 其之前所有未通过者均记录为跳过并写明“位次保留（第 N 位）”。
func RunScan(st *State, bed *Bed, careRelax, minTenureDays int, now time.Time, label string) *ScanResult {
	order := QueueOrder(st)
	holders := ActiveHolderMap(st)
	res := &ScanResult{
		BedID:         bed.ID,
		CareRelax:     careRelax,
		MinTenureDays: minTenureDays,
		StageLabel:    label,
		Rows:          []ScanRow{},
		ScannedAt:     now,
	}
	effectiveTier := bed.Tier - careRelax
	if effectiveTier < CareSelf {
		effectiveTier = CareSelf
	}
	selected := false
	for idx, e := range order {
		pos := idx + 1
		tenure := int(now.Sub(e.RegisteredAt) / (24 * time.Hour))
		row := ScanRow{
			Position:   pos,
			ElderID:    e.ID,
			Name:       e.Name,
			CareLevel:  e.CareLevel,
			TenureDays: tenure,
		}
		if cid, ok := holders[e.ID]; ok {
			row.ChainHolder = true
			row.Decision = "chain_hold"
			row.Reason = fmt.Sprintf("当前为让位链 %s 的持权人，走让位链分配通道，不参与本次普通队列扫描（其普通队列位次仍为第 %d 位）", cid, pos)
			res.Rows = append(res.Rows, row)
			continue
		}
		careOK := e.CareLevel >= effectiveTier
		tenureOK := tenure >= minTenureDays
		switch {
		case !careOK && !tenureOK:
			row.Decision = "skip_both"
			row.Reason = fmt.Sprintf("护理等级%s够不上该床%d级收费档（本次门槛≥%d级），且登记 %d 天不足年限门槛 %d 天；跳过，原位次保留（仍为第 %d 位）",
				CareShort(e.CareLevel), bed.Tier, effectiveTier, tenure, minTenureDays, pos)
		case !careOK:
			row.Decision = "skip_care"
			if careRelax == 0 {
				row.Reason = fmt.Sprintf("护理等级%s够不上空床的%d级收费档，按规则跳过，但原位次保留（仍为第 %d 位，后续空床继续按此位次参与）",
					CareShort(e.CareLevel), bed.Tier, pos)
			} else {
				row.Reason = fmt.Sprintf("放宽后护理门槛为≥%d级，老人%s仍不满足；跳过，位次保留（第 %d 位）",
					effectiveTier, CareShort(e.CareLevel), pos)
			}
		case !tenureOK:
			row.Decision = "skip_tenure"
			row.Reason = fmt.Sprintf("护理等级符合，但登记仅 %d 天、不足当前年限门槛 %d 天；跳过，位次保留（第 %d 位）",
				tenure, minTenureDays, pos)
		default:
			if !selected {
				row.Decision = "selected"
				row.Reason = fmt.Sprintf("护理等级与登记年限均符合，按队列顺序为首位合适人选（第 %d 位）", pos)
				res.SelectedID = e.ID
				res.SelectedName = e.Name
				selected = true
			} else {
				row.Decision = "behind"
				row.Reason = "首位合适人选已产生，排在该人选之后"
			}
		}
		res.Rows = append(res.Rows, row)
	}
	return res
}

// RelaxStage 放宽阶梯中的一级。
type RelaxStage struct {
	Axis          string      `json:"axis"` // base | care | tenure
	CareRelax     int         `json:"care_relax"`
	MinTenureDays int         `json:"min_tenure_days"`
	Label         string      `json:"label"`
	Scan          *ScanResult `json:"scan"`
	HasCandidate  bool        `json:"has_candidate"`
}

// MatchReport 一张空床的完整匹配报告：严格扫描 + 两种放宽顺序的逐级阶梯。
type MatchReport struct {
	Bed            *Bed                    `json:"bed"`
	Now            time.Time               `json:"now"`
	VacantDays     int                     `json:"vacant_days"`
	Stalled        bool                    `json:"stalled"`
	Strict         *ScanResult             `json:"strict"`
	Ladders        map[string][]RelaxStage `json:"ladders"`
	PreferredOrder string                  `json:"preferred_order"`
}

// tenureStepValues 登记年限轴的放宽档位：严格基数 → 约一半 → 0（不重复、递减）。
func tenureStepValues(base int) []int {
	if base <= 0 {
		return []int{0}
	}
	vals := []int{base}
	mid := base / 2
	if mid > 0 && mid < base {
		vals = append(vals, mid)
	}
	vals = append(vals, 0)
	out := []int{vals[0]}
	for _, v := range vals[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

// buildLadder 按院长选定的放宽顺序，生成“一次只放宽一个轴的一档”的逐级扫描路径。
// 先放宽的轴会一路放宽到底，再放宽另一个轴——“先放宽等级还是先放宽年限”由策略决定。
func buildLadder(st *State, bed *Bed, order string, now time.Time) []RelaxStage {
	baseTenure := st.Policy.StrictMinTenureDays
	maxCare := bed.Tier - CareSelf
	if maxCare < 0 {
		maxCare = 0
	}
	careVals := make([]int, 0, maxCare+1)
	for c := 0; c <= maxCare; c++ {
		careVals = append(careVals, c)
	}
	tenureVals := tenureStepValues(baseTenure)

	type step struct {
		care   int
		tenure int
		axis   string
		label  string
	}
	path := []step{{
		care: 0, tenure: tenureVals[0], axis: "base",
		label: fmt.Sprintf("严格匹配：护理等级≥%d级收费档，且登记满 %d 天（院方现行政策）", bed.Tier, tenureVals[0]),
	}}
	if order == OrderCareFirst {
		// 等级轴先行：careRelax 0→1→…→max，年限保持严格基数。
		for _, c := range careVals[1:] {
			eff := bed.Tier - c
			path = append(path, step{
				care: c, tenure: tenureVals[0], axis: "care",
				label: fmt.Sprintf("先放宽护理等级（第%d档）：护理门槛由 %d 级下调至 %d 级，允许护理等级略低的老人承接该收费档床位", c, bed.Tier, eff),
			})
		}
		// 年限轴随后：在等级已放宽到底的基础上，逐级下调登记年限。
		for i := 1; i < len(tenureVals); i++ {
			prev, cur := tenureVals[i-1], tenureVals[i]
			path = append(path, step{
				care: careVals[len(careVals)-1], tenure: cur, axis: "tenure",
				label: fmt.Sprintf("再放宽登记年限：登记门槛由 %d 天下调至 %d 天", prev, cur),
			})
		}
	} else {
		// 年限轴先行。
		for i := 1; i < len(tenureVals); i++ {
			prev, cur := tenureVals[i-1], tenureVals[i]
			path = append(path, step{
				care: 0, tenure: cur, axis: "tenure",
				label: fmt.Sprintf("先放宽登记年限：登记门槛由 %d 天下调至 %d 天", prev, cur),
			})
		}
		for _, c := range careVals[1:] {
			eff := bed.Tier - c
			path = append(path, step{
				care: c, tenure: tenureVals[len(tenureVals)-1], axis: "care",
				label: fmt.Sprintf("再放宽护理等级（第%d档）：护理门槛由 %d 级下调至 %d 级", c, bed.Tier, eff),
			})
		}
	}

	stages := make([]RelaxStage, 0, len(path))
	for _, p := range path {
		scan := RunScan(st, bed, p.care, p.tenure, now, p.label)
		stages = append(stages, RelaxStage{
			Axis: p.axis, CareRelax: p.care, MinTenureDays: p.tenure,
			Label: p.label, Scan: scan, HasCandidate: scan.SelectedID != "",
		})
	}
	return stages
}

// BuildMatchReport 生成一张床的完整匹配报告（两种顺序的阶梯都算好，供院长对比取舍）。
func BuildMatchReport(st *State, bed *Bed, now time.Time) *MatchReport {
	vacantDays := 0
	stalled := false
	if bed.Status == BedVacant && bed.VacatedAt != nil {
		vacantDays = int(now.Sub(*bed.VacatedAt) / (24 * time.Hour))
		if vacantDays < 0 {
			vacantDays = 0
		}
		stalled = vacantDays >= st.Policy.StallThresholdDays
	}
	strict := RunScan(st, bed, 0, st.Policy.StrictMinTenureDays, now, "严格匹配（现行院方政策）")
	return &MatchReport{
		Bed:        bed,
		Now:        now,
		VacantDays: vacantDays,
		Stalled:    stalled,
		Strict:     strict,
		Ladders: map[string][]RelaxStage{
			OrderCareFirst:   buildLadder(st, bed, OrderCareFirst, now),
			OrderTenureFirst: buildLadder(st, bed, OrderTenureFirst, now),
		},
		PreferredOrder: st.Policy.RelaxOrder,
	}
}

// skippedAhead 提取选中者之前被跳过的行，用于分配审计留痕。
func skippedAhead(scan *ScanResult) []map[string]any {
	out := []map[string]any{}
	for _, r := range scan.Rows {
		if r.Decision == "selected" {
			break
		}
		if strings.HasPrefix(r.Decision, "skip") || r.Decision == "chain_hold" {
			out = append(out, map[string]any{
				"position": r.Position, "elder_id": r.ElderID, "name": r.Name,
				"decision": r.Decision, "reason": r.Reason,
			})
		}
	}
	return out
}

// ---------- 登记 / 让位 / 重申请 / 病故 ----------

// RegisterElderInput 新老人登记入参。
type RegisterElderInput struct {
	Name           string `json:"name"`
	Gender         string `json:"gender"`
	Age            int    `json:"age"`
	CareLevel      int    `json:"care_level"`
	Phone          string `json:"phone"`
	FamilyName     string `json:"family_name"`
	FamilyRelation string `json:"family_relation"`
	RegisteredAt   string `json:"registered_at"` // 可选：YYYY-MM-DD 或 RFC3339，缺省为当前时间
	Note           string `json:"note"`
}

// parseFlexTime 兼容 date-only 与 RFC3339。
func parseFlexTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return now, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t.Add(12 * time.Hour), nil
	}
	return time.Time{}, fmt.Errorf("登记日期格式无法识别：%q（应为 YYYY-MM-DD）", s)
}

func registerElder(st *State, now time.Time, in RegisterElderInput) (*Elder, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("老人姓名不能为空")
	}
	if in.CareLevel < CareSelf || in.CareLevel > CareFull {
		return nil, fmt.Errorf("护理等级必须是 1/2/3")
	}
	if in.Age < 0 || in.Age > 130 {
		return nil, fmt.Errorf("年龄不合法")
	}
	regAt, err := parseFlexTime(in.RegisteredAt, now)
	if err != nil {
		return nil, err
	}
	e := &Elder{
		ID:                nextID(st, "E"),
		Name:              name,
		Gender:            in.Gender,
		Age:               in.Age,
		CareLevel:         in.CareLevel,
		Phone:             strings.TrimSpace(in.Phone),
		FamilyName:        strings.TrimSpace(in.FamilyName),
		FamilyRelation:    strings.TrimSpace(in.FamilyRelation),
		RegisteredAt:      regAt,
		FirstRegisteredAt: regAt,
		Status:            ElderWaiting,
		Note:              strings.TrimSpace(in.Note),
		CreatedAt:         now,
	}
	st.Elders = append(st.Elders, e)
	addEvent(st, now, "elder_registered",
		fmt.Sprintf("新老人登记：%s（%s，%d岁，%s）", e.Name, e.Gender, e.Age, CareLabel(e.CareLevel)),
		fmt.Sprintf("登记日 %s，进入普通轮候队列，当前位次第 %d 位。", regAt.Format("2006-01-02"), queuePosition(st, e.ID)),
		map[string]any{"elder_id": e.ID, "care_level": e.CareLevel, "registered_at": regAt})
	return e, nil
}

// YieldPosition 老人主动让位、退出普通轮候（不指定受让人）。
// 这是“半年内再申请按新登记日重排”规则的起点。
func YieldPosition(st *State, now time.Time, elderID, note string) (*Elder, error) {
	e := findElder(st, elderID)
	if e == nil {
		return nil, fmt.Errorf("%w: 老人 %s", ErrNotFound, elderID)
	}
	if e.Status != ElderWaiting {
		return nil, fmt.Errorf("%w: 老人 %s 当前状态为“%s”，不能让位", ErrConflict, e.Name, ElderStatusLabel(e.Status))
	}
	if e.ChainID != "" {
		return nil, fmt.Errorf("%w: 老人 %s 是让位链 %s 的当前持权人，请在让位链页面处理", ErrConflict, e.Name, e.ChainID)
	}
	pos := queuePosition(st, e.ID)
	e.Status = ElderYielded
	t := now
	e.LastYieldedAt = &t
	if strings.TrimSpace(note) != "" {
		e.Note = strings.TrimSpace(note)
	}
	addEvent(st, now, "elder_yielded",
		fmt.Sprintf("老人主动让位：%s（原队列第 %d 位）", e.Name, pos),
		fmt.Sprintf("%s 自愿退出轮候。规则：自让位之日起 %d 天内重新申请的，按新登记日重新排队，原登记位次不再保留。%s",
			e.Name, YieldResetWindowDays, note),
		map[string]any{"elder_id": e.ID, "former_position": pos, "yielded_at": now, "reset_window_days": YieldResetWindowDays})
	return e, nil
}

// ReapplyElder 让位后重新申请：无论是否在半年内，登记日都更新为重新申请日；
// 其中半年内的情形正是题述规则要求的“按新登记日重排”。
func ReapplyElder(st *State, now time.Time, elderID string) (*Elder, error) {
	e := findElder(st, elderID)
	if e == nil {
		return nil, fmt.Errorf("%w: 老人 %s", ErrNotFound, elderID)
	}
	if e.Status != ElderYielded {
		return nil, fmt.Errorf("%w: 老人 %s 当前不是“已让位退出”状态，无需重新申请", ErrConflict, e.Name)
	}
	daysSinceYield := -1
	within := false
	if e.LastYieldedAt != nil {
		daysSinceYield = int(now.Sub(*e.LastYieldedAt) / (24 * time.Hour))
		within = daysSinceYield <= YieldResetWindowDays
	}
	oldDate := e.RegisteredAt.Format("2006-01-02")
	e.Status = ElderWaiting
	e.RegisteredAt = now // 按新登记日重排
	e.ReapplyCount++
	rule := ""
	if within {
		rule = fmt.Sprintf("距让位仅 %d 天（≤%d 天），按规则以重新申请日 %s 作为新登记日重排，原登记日 %s 的位次作废。",
			daysSinceYield, YieldResetWindowDays, now.Format("2006-01-02"), oldDate)
	} else {
		rule = fmt.Sprintf("距让位已 %d 天（超过 %d 天），本次重新申请按新登记日 %s 登记排队。",
			daysSinceYield, YieldResetWindowDays, now.Format("2006-01-02"))
	}
	addEvent(st, now, "elder_reapplied",
		fmt.Sprintf("让位后重新申请：%s（第 %d 次）", e.Name, e.ReapplyCount),
		rule,
		map[string]any{"elder_id": e.ID, "within_window": within, "days_since_yield": daysSinceYield, "new_registered_at": now})
	return e, nil
}

// MarkElderDeceased 标记老人病故，并对其参与的所有活跃让位链执行病故位次处理。
func MarkElderDeceased(st *State, now time.Time, elderID string) ([]ChainDeathRecord, error) {
	e := findElder(st, elderID)
	if e == nil {
		return nil, fmt.Errorf("%w: 老人 %s", ErrNotFound, elderID)
	}
	if e.Status == ElderDeceased {
		return nil, fmt.Errorf("老人 %s 已标记为病故", e.Name)
	}
	e.Status = ElderDeceased
	t := now
	e.DiedAt = &t
	records := []ChainDeathRecord{}
	for _, ch := range st.Chains {
		if ch.Status != ChainActive {
			continue
		}
		for i := range ch.Members {
			if ch.Members[i].ElderID == elderID && ch.Members[i].Alive {
				records = append(records, *resolveChainDeath(st, ch, i, now))
			}
		}
	}
	addEvent(st, now, "elder_deceased",
		fmt.Sprintf("老人病故登记：%s（%s）", e.Name, e.ID),
		fmt.Sprintf("已标记病故；触发 %d 条让位链的位次计算。", len(records)),
		map[string]any{"elder_id": e.ID, "chain_records": len(records)})
	return records, nil
}

// ---------- 床位与分配 ----------

// RegisterBedInput 新增床位入参。
type RegisterBedInput struct {
	Code       string `json:"code"`
	Room       string `json:"room"`
	Tier       int    `json:"tier"`
	FeeMonthly int    `json:"fee_monthly"`
}

func registerBed(st *State, now time.Time, in RegisterBedInput) (*Bed, error) {
	code := strings.TrimSpace(in.Code)
	if code == "" {
		return nil, fmt.Errorf("床位号不能为空")
	}
	if in.Tier < CareSelf || in.Tier > CareFull {
		return nil, fmt.Errorf("收费档必须是 1/2/3")
	}
	if in.FeeMonthly < 0 || in.FeeMonthly > 1000000 {
		return nil, fmt.Errorf("月收费不合法")
	}
	for _, b := range st.Beds {
		if b.Code == code {
			return nil, fmt.Errorf("%w: 床位号 %s 已存在", ErrConflict, code)
		}
	}
	b := &Bed{
		ID:         nextID(st, "B"),
		Code:       code,
		Room:       strings.TrimSpace(in.Room),
		Tier:       in.Tier,
		FeeMonthly: in.FeeMonthly,
		Status:     BedVacant,
		CreatedAt:  now,
	}
	t := now
	b.VacatedAt = &t
	st.Beds = append(st.Beds, b)
	addEvent(st, now, "bed_created", fmt.Sprintf("新增空床：%s（%s 收费档，%d 元/月）", code, CareLabel(in.Tier), in.FeeMonthly),
		"", map[string]any{"bed_id": b.ID, "code": code, "tier": in.Tier})
	return b, nil
}

// VacateBed 办理床位空出（病故腾床 / 出院 / 其他），这是触发重新匹配的起点。
func VacateBed(st *State, now time.Time, bedID, reason string) (*Bed, error) {
	bed := findBed(st, bedID)
	if bed == nil {
		return nil, fmt.Errorf("%w: 床位 %s", ErrNotFound, bedID)
	}
	if bed.Status != BedOccupied {
		return nil, fmt.Errorf("%w: 床位 %s 当前不是在住状态", ErrConflict, bed.Code)
	}
	reasonText := map[string]string{
		"deceased":  "原住客病故，床位空出",
		"discharge": "原住客出院/离院，床位空出",
		"other":     "床位腾退",
	}[reason]
	if reasonText == "" {
		reasonText = "床位腾退"
		reason = "other"
	}
	if occ := findElder(st, bed.OccupantID); occ != nil {
		if reason == "deceased" {
			if _, err := MarkElderDeceased(st, now, occ.ID); err != nil {
				return nil, err
			}
		} else {
			occ.Status = ElderDischarged
		}
	}
	bed.Status = BedVacant
	bed.OccupantID = ""
	t := now
	bed.VacatedAt = &t
	addEvent(st, now, "bed_vacated", fmt.Sprintf("床位空出：%s", bed.Code),
		reasonText+"，系统可对该床启动轮候匹配。", map[string]any{"bed_id": bed.ID, "reason": reason})
	return bed, nil
}

// admit 执行入住的内部事务：更新老人与床位状态并写审计。
func admit(st *State, bed *Bed, e *Elder, now time.Time, data map[string]any) (*Bed, *Elder, error) {
	e.Status = ElderAdmitted
	e.AdmittedBedID = bed.ID
	e.ChainID = ""
	bed.Status = BedOccupied
	bed.OccupantID = e.ID
	bed.VacatedAt = nil
	detail := fmt.Sprintf("%s（%s）按匹配结果入住 %s（%s 收费档，%d 元/月）。",
		e.Name, ElderStatusLabel(ElderWaiting), bed.Code, CareLabel(bed.Tier), bed.FeeMonthly)
	if rel, ok := data["relaxed"].(bool); ok && rel {
		detail += " 本次为院长放宽策略后的分配，已在审计中标注放宽档位。"
	}
	addEvent(st, now, "allocation_confirmed",
		fmt.Sprintf("分配确认：%s → %s", e.Name, bed.Code), detail, data)
	return bed, e, nil
}

// AllocateBed 从某次匹配扫描结果中确认分配。服务端会按所传放宽参数重新扫描复核，
// 只有该档位下的首位合适人选才能被分配，保证“所见即所分”、审计链不可绕过。
func AllocateBed(st *State, now time.Time, bedID, elderID string, careRelax, minTenureDays int) (*Bed, *Elder, error) {
	bed := findBed(st, bedID)
	if bed == nil {
		return nil, nil, fmt.Errorf("%w: 床位 %s", ErrNotFound, bedID)
	}
	if bed.Status != BedVacant {
		return nil, nil, fmt.Errorf("%w: 床位 %s 当前不是空床", ErrConflict, bed.Code)
	}
	e := findElder(st, elderID)
	if e == nil {
		return nil, nil, fmt.Errorf("%w: 老人 %s", ErrNotFound, elderID)
	}
	if e.Status != ElderWaiting {
		return nil, nil, fmt.Errorf("%w: 老人 %s 当前状态为“%s”，不能分配", ErrConflict, e.Name, ElderStatusLabel(e.Status))
	}
	if e.ChainID != "" {
		return nil, nil, fmt.Errorf("%w: 老人 %s 持有让位链 %s 名额，请走让位链分配", ErrConflict, e.Name, e.ChainID)
	}
	if careRelax < 0 || careRelax > CareFull || minTenureDays < 0 {
		return nil, nil, fmt.Errorf("放宽参数非法：care_relax=%d min_tenure_days=%d", careRelax, minTenureDays)
	}
	scan := RunScan(st, bed, careRelax, minTenureDays, now, "分配前复核")
	if scan.SelectedID != e.ID {
		if scan.SelectedID == "" {
			return nil, nil, fmt.Errorf("%w: 按所传档位（护理放宽 %d 档、登记年限门槛 %d 天）复核，该档位下没有任何合适人选，不能将 %s 分配给 %s；请从匹配报告中选择有候选的档位",
				ErrConflict, careRelax, minTenureDays, e.Name, bed.Code)
		}
		return nil, nil, fmt.Errorf("%w: 按该放宽档位复核，首位合适人选是 %s，不能将 %s 分配给 %s；请从匹配报告的对应阶梯中选择",
			ErrConflict, scan.SelectedName, e.Name, bed.Code)
	}
	data := map[string]any{
		"channel":         "queue",
		"bed_id":          bed.ID,
		"elder_id":        e.ID,
		"care_relax":      careRelax,
		"min_tenure_days": minTenureDays,
		"relaxed":         careRelax > 0 || minTenureDays < st.Policy.StrictMinTenureDays,
		"skipped_ahead":   skippedAhead(scan),
	}
	return admit(st, bed, e, now, data)
}

// ---------- 让位链 ----------

// CreateChainInput 发起一条让位链（老人把位次主张让给已在名单且登记满一年的兄弟姐妹）。
type CreateChainInput struct {
	GrantorID   string `json:"grantor_id"`
	RecipientID string `json:"recipient_id"`
	Relation    string `json:"relation"`
}

// CreateChain 发起让位链。
func CreateChain(st *State, now time.Time, in CreateChainInput) (*YieldChain, error) {
	grantor := findElder(st, in.GrantorID)
	if grantor == nil {
		return nil, fmt.Errorf("%w: 让出老人 %s", ErrNotFound, in.GrantorID)
	}
	recip := findElder(st, in.RecipientID)
	if recip == nil {
		return nil, fmt.Errorf("%w: 受让老人 %s", ErrNotFound, in.RecipientID)
	}
	relation := strings.TrimSpace(in.Relation)
	if relation == "" {
		return nil, fmt.Errorf("请填写双方亲属关系（如 兄妹、姐弟、姐妹）")
	}
	if grantor.ID == recip.ID {
		return nil, fmt.Errorf("受让人不能是让出老人本人")
	}
	if grantor.Status != ElderWaiting {
		return nil, fmt.Errorf("让出方 %s 当前状态为“%s”，须在轮候名单中才能发起让位", grantor.Name, ElderStatusLabel(grantor.Status))
	}
	if recip.Status != ElderWaiting {
		return nil, fmt.Errorf("受让人 %s 当前状态为“%s”，须已在轮候名单且轮候中", recip.Name, ElderStatusLabel(recip.Status))
	}
	if isActiveChainMember(st, grantor.ID) {
		return nil, fmt.Errorf("让出方 %s 已在一条进行中的让位链上；如需继续传递，请使用“追加让位”", grantor.Name)
	}
	if isActiveChainMember(st, recip.ID) {
		return nil, fmt.Errorf("受让人 %s 已在一条进行中的让位链上，不能重复受让", recip.Name)
	}
	tenure := int(now.Sub(recip.RegisteredAt) / (24 * time.Hour))
	if tenure < SiblingTenureDays {
		return nil, fmt.Errorf("让位给兄弟姐妹的前提不满足：%s 虽已在轮候名单，但登记仅 %d 天，未满一年（%d 天）",
			recip.Name, tenure, SiblingTenureDays)
	}
	pos := queuePosition(st, grantor.ID)
	id := nextID(st, "C")
	ch := &YieldChain{
		ID:                 id,
		AnchorElderID:      grantor.ID,
		AnchorName:         grantor.Name,
		AnchorRegisteredAt: grantor.RegisteredAt,
		AnchorPosition:     pos,
		Members:            []ChainMember{},
		HolderElderID:      recip.ID,
		Status:             ChainActive,
		CreatedAt:          now,
		DeathRecords:       []ChainDeathRecord{},
	}
	ch.Members = append(ch.Members,
		ChainMember{ElderID: grantor.ID, Name: grantor.Name, Role: "发起人", JoinedAt: now, Alive: true},
		ChainMember{ElderID: recip.ID, Name: recip.Name, Role: "第一受让人", RelationToPrev: relation, JoinedAt: now, Alive: true},
	)
	st.Chains = append(st.Chains, ch)

	// 发起人主动让位：退出普通队列并记录让位时间（半年内重新申请按新登记日重排）。
	grantor.Status = ElderYielded
	t := now
	grantor.LastYieldedAt = &t
	recip.ChainID = ch.ID

	addEvent(st, now, "yield_created",
		fmt.Sprintf("发起让位链 %s：%s →（%s）%s", id, grantor.Name, relation, recip.Name),
		fmt.Sprintf("受让人已在轮候名单且登记 %d 天（≥%d 天），符合让位给兄弟姐妹的前提；链权锚定发起人登记日 %s（发起时普通队列第 %d 位）。发起人退出普通轮候。",
			tenure, SiblingTenureDays, grantor.RegisteredAt.Format("2006-01-02"), pos),
		map[string]any{"chain_id": id, "grantor_id": grantor.ID, "recipient_id": recip.ID, "relation": relation, "anchor_position": pos, "recipient_tenure_days": tenure})
	return ch, nil
}

// AddChainLink 当前持权人把链权继续让给另一位符合条件的兄弟姐妹。
func AddChainLink(st *State, now time.Time, chainID, recipientID, relation string) (*YieldChain, error) {
	ch := findChain(st, chainID)
	if ch == nil {
		return nil, fmt.Errorf("%w: 让位链 %s", ErrNotFound, chainID)
	}
	if ch.Status != ChainActive {
		return nil, fmt.Errorf("%w: 让位链 %s 状态为“%s”，不能追加让位", ErrConflict, ch.ID, ChainStatusLabel(ch.Status))
	}
	holder := findElder(st, ch.HolderElderID)
	if holder == nil || holder.Status == ElderDeceased {
		return nil, fmt.Errorf("%w: 链 %s 当前持权人不可用，请先处理病故位次", ErrConflict, ch.ID)
	}
	recip := findElder(st, recipientID)
	if recip == nil {
		return nil, fmt.Errorf("%w: 受让老人 %s", ErrNotFound, recipientID)
	}
	relation = strings.TrimSpace(relation)
	if relation == "" {
		return nil, fmt.Errorf("请填写双方亲属关系")
	}
	if recip.ID == holder.ID {
		return nil, fmt.Errorf("受让人不能是当前持权人本人")
	}
	if recip.Status != ElderWaiting {
		return nil, fmt.Errorf("受让人 %s 当前状态为“%s”，须已在轮候名单中", recip.Name, ElderStatusLabel(recip.Status))
	}
	if isActiveChainMember(st, recip.ID) {
		return nil, fmt.Errorf("受让人 %s 已在一条进行中的让位链上（含本链），不能重复加入", recip.Name)
	}
	tenure := int(now.Sub(recip.RegisteredAt) / (24 * time.Hour))
	if tenure < SiblingTenureDays {
		return nil, fmt.Errorf("让位给兄弟姐妹的前提不满足：%s 登记仅 %d 天，未满一年（%d 天）", recip.Name, tenure, SiblingTenureDays)
	}
	roleNum := len(ch.Members) // 新节点的成员下标，同时是“第 N 受让人”的 N
	ch.Members = append(ch.Members, ChainMember{
		ElderID: recip.ID, Name: recip.Name,
		Role:           fmt.Sprintf("第%s受让人", ChineseOrdinal(roleNum)),
		RelationToPrev: relation, JoinedAt: now, Alive: true,
	})
	if old := findElder(st, ch.HolderElderID); old != nil {
		old.ChainID = ""
	}
	ch.HolderElderID = recip.ID
	recip.ChainID = ch.ID
	addEvent(st, now, "yield_link_added",
		fmt.Sprintf("让位链 %s 追加传递：%s →（%s）%s", ch.ID, holder.Name, relation, recip.Name),
		fmt.Sprintf("新受让人 %s 已在轮候名单且登记 %d 天（满一年）；链权锚点不变（%s 登记日，快照第 %d 位）。",
			recip.Name, tenure, ch.AnchorName, ch.AnchorPosition),
		map[string]any{"chain_id": ch.ID, "from_id": holder.ID, "recipient_id": recip.ID, "relation": relation, "anchor_position": ch.AnchorPosition})
	return ch, nil
}

// resolveChainDeath 执行链上某成员病故后的位次计算（核心规则，见 README“让位链病故规则”）。
func resolveChainDeath(st *State, ch *YieldChain, memberIdx int, now time.Time) *ChainDeathRecord {
	m := &ch.Members[memberIdx]
	m.Alive = false
	died := now
	m.DiedAt = &died
	oldHolderID := ch.HolderElderID
	rec := &ChainDeathRecord{
		At: now, ElderID: m.ElderID, ElderName: m.Name,
		DeceasedRole: m.Role, Policy: st.Policy.ChainDeathPolicy,
		OldHolderID: oldHolderID,
	}

	dissolve := func(msg string) *ChainDeathRecord {
		ch.Status = ChainDissolved
		ch.HolderElderID = ""
		ch.ResolvedAt = &now
		ch.ResolutionNote = msg
		clearHolderMarkers(st, ch)
		rec.Result = "dissolved"
		rec.Message = msg
		ch.DeathRecords = append(ch.DeathRecords, *rec)
		addEvent(st, now, "chain_death",
			fmt.Sprintf("让位链 %s 终止：%s 病故", ch.ID, m.Name), msg,
			map[string]any{"chain_id": ch.ID, "record": rec})
		return rec
	}

	if st.Policy.ChainDeathPolicy == DeathDissolve {
		return dissolve(fmt.Sprintf(
			"链上 %s（%s）病故；按院长设定的“链终止”策略，让位链 %s 立即终止，链上未使用的名额回归普通轮候队列、按登记日重新扫描分配；后面几位在链上的受让位次一并失效，其各自独立的轮候位次不受影响。",
			m.Name, m.Role, ch.ID))
	}

	// 默认策略：回退到链上最近的在世节点承接，锚定位次不变。
	newIdx := -1
	for j := len(ch.Members) - 1; j >= 0; j-- {
		if ch.Members[j].Alive {
			newIdx = j
			break
		}
	}
	if newIdx == -1 {
		return dissolve("让位链上所有成员均已病故，链终止；名额回归普通轮候队列按登记日扫描分配。")
	}
	newHolder := ch.Members[newIdx]
	rec.NewHolderID = newHolder.ElderID
	if newHolder.ElderID == oldHolderID {
		rec.Result = "unchanged"
		rec.Message = fmt.Sprintf(
			"病故者 %s（%s）是已完成传递的中间/历史节点；当前链尾持权人仍为 %s，链继续有效。链权始终锚定发起人 %s 的登记日（发起时队列第 %d 位），“后面几位”的位次不因病故重排。",
			m.Name, m.Role, newHolder.Name, ch.AnchorName, ch.AnchorPosition)
	} else {
		ch.HolderElderID = newHolder.ElderID
		if old := findElder(st, oldHolderID); old != nil {
			old.ChainID = ""
		}
		nh := findElder(st, newHolder.ElderID)
		if nh != nil {
			nh.ChainID = ch.ID
			if nh.Status == ElderYielded {
				// 回退到发起人：其当初因让位退出队列，现因链权回退而恢复轮候身份；
				// 登记日保持原锚点，不触发“半年内重新申请按新登记日重排”（那是本人主动重新申请的规则）。
				nh.Status = ElderWaiting
			}
		}
		rec.Result = "reverted"
		rec.Message = fmt.Sprintf(
			"当前持权人 %s 病故；按“最近在世节点回退承接”规则，链权回退至 %s（%s）。链权位次仍锚定发起人 %s 的登记日（发起时普通队列第 %d 位），链上后续位次不整体后移、不重新排队；若回退路径上的节点也相继病故，则逐次向前回退，直至无人承接时链终止、名额回大队列。",
			holderName(st, oldHolderID), newHolder.Name, newHolder.Role, ch.AnchorName, ch.AnchorPosition)
	}
	ch.DeathRecords = append(ch.DeathRecords, *rec)
	addEvent(st, now, "chain_death",
		fmt.Sprintf("让位链 %s 病故位次处理：%s", ch.ID, rec.Result), rec.Message,
		map[string]any{"chain_id": ch.ID, "record": rec})
	return rec
}

// AllocateViaChain 用活跃让位链的当前持权人承接一张空床（仍执行护理等级匹配校验）。
func AllocateViaChain(st *State, now time.Time, chainID, bedID string) (*YieldChain, *Bed, *Elder, error) {
	ch := findChain(st, chainID)
	if ch == nil {
		return nil, nil, nil, fmt.Errorf("%w: 让位链 %s", ErrNotFound, chainID)
	}
	if ch.Status != ChainActive {
		return nil, nil, nil, fmt.Errorf("%w: 让位链 %s 已%s", ErrConflict, ch.ID, ChainStatusLabel(ch.Status))
	}
	bed := findBed(st, bedID)
	if bed == nil {
		return nil, nil, nil, fmt.Errorf("%w: 床位 %s", ErrNotFound, bedID)
	}
	if bed.Status != BedVacant {
		return nil, nil, nil, fmt.Errorf("%w: 床位 %s 当前不是空床", ErrConflict, bed.Code)
	}
	holder := findElder(st, ch.HolderElderID)
	if holder == nil || holder.Status == ElderDeceased {
		return nil, nil, nil, fmt.Errorf("%w: 链 %s 持权人不可用，请先处理病故", ErrConflict, ch.ID)
	}
	if holder.CareLevel < bed.Tier {
		return nil, nil, nil, fmt.Errorf(
			"链权持权人 %s 的护理等级为%s，够不上床位 %s 的%d级收费档；请改选等级匹配的空床，或在普通匹配通道由院长决定放宽策略",
			holder.Name, CareShort(holder.CareLevel), bed.Code, bed.Tier)
	}
	data := map[string]any{
		"channel": "yield_chain", "chain_id": ch.ID, "bed_id": bed.ID, "elder_id": holder.ID,
		"anchor_position": ch.AnchorPosition,
	}
	b, e, err := admit(st, bed, holder, now, data)
	if err != nil {
		return nil, nil, nil, err
	}
	ch.Status = ChainFulfilled
	t := now
	ch.ResolvedAt = &t
	ch.ResolutionNote = fmt.Sprintf("让位链 %s 履行完毕：链权持权人 %s 入住 %s；链权锚定 %s 登记位次（第 %d 位）。",
		ch.ID, holder.Name, bed.Code, ch.AnchorName, ch.AnchorPosition)
	addEvent(st, now, "chain_allocated",
		fmt.Sprintf("让位链分配：%s（链 %s）入住 %s", holder.Name, ch.ID, bed.Code),
		ch.ResolutionNote, map[string]any{"chain_id": ch.ID, "bed_id": bed.ID, "elder_id": holder.ID})
	return ch, b, e, nil
}

// ---------- 策略 ----------

// UpdatePolicy 更新院长策略并校验取值。
func UpdatePolicy(st *State, now time.Time, p Policy) (*Policy, error) {
	if p.RelaxOrder != OrderCareFirst && p.RelaxOrder != OrderTenureFirst {
		return nil, fmt.Errorf("放宽顺序只能是 care_first 或 tenure_first")
	}
	if p.ChainDeathPolicy != DeathRevert && p.ChainDeathPolicy != DeathDissolve {
		return nil, fmt.Errorf("链病故策略只能是 revert_nearest_living 或 dissolve_to_queue")
	}
	if p.StallThresholdDays < 1 || p.StallThresholdDays > 3650 {
		return nil, fmt.Errorf("空床久置阈值需在 1..3650 天之间")
	}
	if p.StrictMinTenureDays < 0 || p.StrictMinTenureDays > 3650 {
		return nil, fmt.Errorf("严格登记年限门槛需在 0..3650 天之间")
	}
	old := st.Policy
	st.Policy = p
	addEvent(st, now, "policy_updated", "院长更新匹配策略",
		fmt.Sprintf("放宽顺序：%s→%s；久置阈值：%d→%d 天；严格年限门槛：%d→%d 天；链病故策略：%s→%s",
			old.RelaxOrder, p.RelaxOrder, old.StallThresholdDays, p.StallThresholdDays,
			old.StrictMinTenureDays, p.StrictMinTenureDays, old.ChainDeathPolicy, p.ChainDeathPolicy),
		map[string]any{"old": old, "new": p})
	return &st.Policy, nil
}
