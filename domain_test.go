package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time {
	return time.Date(2026, 12, 8, 9, 30, 0, 0, time.FixedZone("CST", 8*3600))
}

func mustSeed(t *testing.T) *State {
	t.Helper()
	return Seed(fixedNow())
}

func rowByID(r *ScanResult, id string) *ScanRow {
	for i := range r.Rows {
		if r.Rows[i].ElderID == id {
			return &r.Rows[i]
		}
	}
	return nil
}

// 题述核心规则：等级够不上收费档 → 跳过，但位次保留；后续扫描位次不变。
func TestSkipCareRetainsPosition(t *testing.T) {
	now := fixedNow()
	st := &State{
		Counters: map[string]int{},
		Policy:   Policy{RelaxOrder: OrderCareFirst, StallThresholdDays: 30, StrictMinTenureDays: 0, ChainDeathPolicy: DeathRevert},
		Events:   []*Event{},
	}
	old := now.Add(-100 * 24 * time.Hour)
	recent := now.Add(-50 * 24 * time.Hour)
	a := &Elder{ID: "E001", Name: "甲", CareLevel: CareSelf, RegisteredAt: old, FirstRegisteredAt: old, Status: ElderWaiting, CreatedAt: old}
	b := &Elder{ID: "E002", Name: "乙", CareLevel: CareFull, RegisteredAt: recent, FirstRegisteredAt: recent, Status: ElderWaiting, CreatedAt: recent}
	bed := &Bed{ID: "B001", Code: "3-301", Tier: CareFull, Status: BedVacant, VacatedAt: &now, CreatedAt: now}
	st.Elders = []*Elder{a, b}
	st.Beds = []*Bed{bed}

	scan1 := RunScan(st, bed, 0, 0, now, "s1")
	if scan1.SelectedID != "E002" {
		t.Fatalf("期望首位合适人选 E002，实际 %q", scan1.SelectedID)
	}
	ra := rowByID(scan1, "E001")
	if ra == nil || ra.Decision != "skip_care" {
		t.Fatalf("E001 应判定 skip_care，实际 %+v", ra)
	}
	if ra.Position != 1 || !strings.Contains(ra.Reason, "原位次保留") {
		t.Fatalf("E001 应保留第 1 位并说明，实际 pos=%d reason=%s", ra.Position, ra.Reason)
	}

	// 再来一张床扫描：E001 仍是第 1 位、仍被跳过（位次没有因跳过而变化）。
	bed2 := &Bed{ID: "B002", Code: "3-302", Tier: CareFull, Status: BedVacant, VacatedAt: &now, CreatedAt: now}
	st.Beds = append(st.Beds, bed2)
	scan2 := RunScan(st, bed2, 0, 0, now, "s2")
	ra2 := rowByID(scan2, "E001")
	if ra2.Position != 1 || ra2.Decision != "skip_care" {
		t.Fatalf("第二次扫描 E001 位次/判定错误: %+v", ra2)
	}

	// 分配复核：只有该档位首位人选 E002 可分配；强行分配 E001 被拒。
	if _, _, err := AllocateBed(st, now, "B001", "E001", 0, 0); err == nil {
		t.Fatal("把非首位人选 E001 分配给 B001 应被拒绝")
	}
	if _, _, err := AllocateBed(st, now, "B001", "E002", 0, 0); err != nil {
		t.Fatalf("分配 E002 应成功: %v", err)
	}
	if bed.Status != BedOccupied || bed.OccupantID != "E002" || b.Status != ElderAdmitted {
		t.Fatalf("分配后状态错误: bed=%s occ=%s elder=%s", bed.Status, bed.OccupantID, b.Status)
	}
}

// 种子剧本：B010 严格扫描无人；两种放宽顺序分别命中不同老人（院长取舍有真实差异）。
func TestSeedDilemmaRelaxationOrders(t *testing.T) {
	st := mustSeed(t)
	now := fixedNow()
	bed := findBed(st, "B010")
	if bed == nil || bed.Code != "3号楼-301-2" {
		t.Fatal("种子床位 B010 缺失")
	}
	rep := BuildMatchReport(st, bed, now)
	if !rep.Stalled {
		t.Fatalf("B010 空置 46 天应判定久置（阈值 30），vacantDays=%d", rep.VacantDays)
	}
	if rep.Strict.SelectedID != "" {
		t.Fatalf("严格扫描不应有合适人选，实际选中 %s", rep.Strict.SelectedName)
	}
	// 严格扫描里 E001（第1位）必须是等级跳过且位次保留。
	r1 := rowByID(rep.Strict, "E001")
	if r1 == nil || r1.Decision != "skip_care" || r1.Position != 1 {
		t.Fatalf("严格扫描 E001 判定错误: %+v", r1)
	}
	// 持权人 E016 走链通道，不参与普通扫描选中。
	r16 := rowByID(rep.Strict, "E016")
	if r16 == nil || r16.Decision != "chain_hold" {
		t.Fatalf("链持权人 E016 应标记 chain_hold，实际 %+v", r16)
	}

	careLadder := rep.Ladders[OrderCareFirst]
	if len(careLadder) < 2 || !careLadder[1].HasCandidate || careLadder[1].Scan.SelectedID != "E001" {
		t.Fatalf("等级优先第一级放宽应命中 E001，实际阶梯: %+v", careLadder)
	}
	if careLadder[1].CareRelax != 1 || careLadder[1].MinTenureDays != 365 {
		t.Fatalf("等级优先首放宽档参数错误: %+v", careLadder[1])
	}

	tenureLadder := rep.Ladders[OrderTenureFirst]
	// 严格档无候选；年限降到约半年（182 天）那一级应命中登记 200 天的 E008。
	var hit *RelaxStage
	for i := range tenureLadder {
		if tenureLadder[i].HasCandidate {
			hit = &tenureLadder[i]
			break
		}
	}
	if hit == nil || hit.Scan.SelectedID != "E008" {
		t.Fatalf("年限优先首个候选应是 E008（韩秀英），实际 %+v", tenureLadder)
	}
	if hit.CareRelax != 0 || hit.MinTenureDays != 182 {
		t.Fatalf("年限优先首命中档应为 care=0 tenure=182，实际 %+v", hit)
	}

	// 两条路径都能通过服务端复核完成分配（在各自的种子副本上）。
	st2 := mustSeed(t)
	if _, _, err := AllocateBed(st2, now, "B010", "E001", 1, 365); err != nil {
		t.Fatalf("等级放宽路径分配 E001 失败: %v", err)
	}
	st3 := mustSeed(t)
	if _, _, err := AllocateBed(st3, now, "B010", "E008", 0, 182); err != nil {
		t.Fatalf("年限放宽路径分配 E008 失败: %v", err)
	}
}

// 主动让位后半年内重新申请：按新登记日重排。
func TestYieldReapplySixMonthRule(t *testing.T) {
	now := fixedNow()
	st := &State{Counters: map[string]int{}, Policy: DefaultPolicy(), Events: []*Event{}}
	oldReg := now.Add(-2000 * 24 * time.Hour)
	e := &Elder{ID: "E001", Name: "赵春生", CareLevel: CareSemi, RegisteredAt: oldReg, FirstRegisteredAt: oldReg, Status: ElderWaiting, CreatedAt: oldReg}
	st.Elders = []*Elder{e}

	yieldAt := now
	if _, err := YieldPosition(st, yieldAt, "E001", "想回老家住一阵"); err != nil {
		t.Fatal(err)
	}
	if e.Status != ElderYielded || e.LastYieldedAt == nil {
		t.Fatal("让位后状态应为 yielded 并记录让位时间")
	}
	// 30 天后回来：必须按新登记日重排。
	reapplyAt := yieldAt.Add(30 * 24 * time.Hour)
	if _, err := ReapplyElder(st, reapplyAt, "E001"); err != nil {
		t.Fatal(err)
	}
	if e.Status != ElderWaiting || !e.RegisteredAt.Equal(reapplyAt) {
		t.Fatalf("半年内重申请应把登记日重置为申请日 %s，实际 %s", reapplyAt, e.RegisteredAt)
	}
	if e.ReapplyCount != 1 {
		t.Fatal("重新申请次数应为 1")
	}

	// 再次让位，200 天后（超过半年）再申请：同样以新登记日登记。
	yieldAt2 := reapplyAt.Add(10 * 24 * time.Hour)
	if _, err := YieldPosition(st, yieldAt2, "E001", ""); err != nil {
		t.Fatal(err)
	}
	later := yieldAt2.Add(200 * 24 * time.Hour)
	if _, err := ReapplyElder(st, later, "E001"); err != nil {
		t.Fatal(err)
	}
	if !e.RegisteredAt.Equal(later) {
		t.Fatalf("超半年重申请也应按新登记日，实际 %s", e.RegisteredAt)
	}

	// 轮候中状态调用 reapply 应冲突。
	if _, err := ReapplyElder(st, later.Add(time.Hour), "E001"); err == nil {
		t.Fatal("轮候中老人重新申请应报错")
	}
}

// 让位给兄弟姐妹的前提：对方在名单且登记满一年。
func TestSiblingTransferPrerequisites(t *testing.T) {
	now := fixedNow()
	st := mustSeed(t)

	// E011 登记仅 60 天 → 不满一年，拒绝。
	if _, err := CreateChain(st, now, CreateChainInput{GrantorID: "E001", RecipientID: "E011", Relation: "兄妹"}); err == nil ||
		!strings.Contains(err.Error(), "满一年") {
		t.Fatalf("登记不满一年应被拒绝，实际: %v", err)
	}
	// 受让人不存在 → NotFound。
	if _, err := CreateChain(st, now, CreateChainInput{GrantorID: "E001", RecipientID: "E999", Relation: "兄妹"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在受让人应返回 ErrNotFound，实际 %v", err)
	}
	// 亲属关系为空 → 拒绝。
	if _, err := CreateChain(st, now, CreateChainInput{GrantorID: "E001", RecipientID: "E007", Relation: ""}); err == nil {
		t.Fatal("缺少亲属关系应被拒绝")
	}
	// E014 已在 C001 链上 → 不能重复受让。
	if _, err := CreateChain(st, now, CreateChainInput{GrantorID: "E002", RecipientID: "E014", Relation: "兄妹"}); err == nil ||
		!strings.Contains(err.Error(), "进行中的让位链") {
		t.Fatalf("链上成员重复受让应被拒绝，实际: %v", err)
	}

	// 合法发起：E001（原第 1 位）→ E007（登记 900 天）。
	ch, err := CreateChain(st, now, CreateChainInput{GrantorID: "E001", RecipientID: "E007", Relation: "兄妹"})
	if err != nil {
		t.Fatalf("合法让位应成功: %v", err)
	}
	if ch.ID != "C002" || ch.AnchorPosition != 1 || ch.HolderElderID != "E007" {
		t.Fatalf("新链字段错误: %+v", ch)
	}
	e001 := findElder(st, "E001")
	if e001.Status != ElderYielded || e001.LastYieldedAt == nil {
		t.Fatal("发起人应退出普通轮候并记录让位时间")
	}
	if findElder(st, "E007").ChainID != "C002" {
		t.Fatal("受让人应被标记为链 C002 持权人")
	}

	// 追加传递也受一年前提约束：E012 登记 20 天不行。
	if _, err := AddChainLink(st, now, "C002", "E012", "兄妹"); err == nil ||
		!strings.Contains(err.Error(), "满一年") {
		t.Fatalf("追加让位给不满一年者应拒绝，实际: %v", err)
	}
	if _, err := AddChainLink(st, now, "C002", "E003", "姐弟"); err != nil {
		t.Fatalf("追加给 E003（登记1300天）应成功: %v", err)
	}
	if ch.HolderElderID != "E003" || len(ch.Members) != 3 {
		t.Fatalf("追加后持权人/节点数错误: holder=%s members=%d", ch.HolderElderID, len(ch.Members))
	}
}

// 让位链病故位次算法：回退策略逐节点回退；中间节点病故不影响持权人；全死则终止。
func TestChainDeathRevertRule(t *testing.T) {
	now := fixedNow()

	// 场景一：从链尾持权人开始依次病故，逐次向前回退。
	st := mustSeed(t)
	ch := findChain(st, "C001")
	if ch.HolderElderID != "E016" {
		t.Fatal("种子链持权人应为 E016")
	}
	recs, err := MarkElderDeceased(st, now, "E016")
	if err != nil || len(recs) != 1 {
		t.Fatalf("E016 病故处理失败: recs=%d err=%v", len(recs), err)
	}
	if ch.HolderElderID != "E015" || recs[0].Result != "reverted" || recs[0].NewHolderID != "E015" {
		t.Fatalf("E016 病故应回退至 E015: holder=%s rec=%+v", ch.HolderElderID, recs[0])
	}
	if findElder(st, "E015").ChainID != "C001" || findElder(st, "E016").Status != ElderDeceased {
		t.Fatal("持权标记/病故状态错误")
	}

	if _, err := MarkElderDeceased(st, now.Add(24*time.Hour), "E015"); err != nil {
		t.Fatal(err)
	}
	if ch.HolderElderID != "E014" {
		t.Fatalf("E015 病故应回退至 E014，实际 %s", ch.HolderElderID)
	}
	if _, err := MarkElderDeceased(st, now.Add(48*time.Hour), "E014"); err != nil {
		t.Fatal(err)
	}
	if ch.HolderElderID != "E013" {
		t.Fatalf("E014 病故应回退至发起人 E013，实际 %s", ch.HolderElderID)
	}
	e013 := findElder(st, "E013")
	if e013.Status != ElderWaiting {
		t.Fatalf("回退到发起人时应恢复轮候身份（保持原锚点登记日），状态=%s", e013.Status)
	}
	if !e013.RegisteredAt.Equal(now.Add(-1100 * 24 * time.Hour)) {
		t.Fatal("回退承接不应重置发起人登记日（锚点不变）")
	}
	// 发起人也病故 → 无人承接 → 链终止、名额回队。
	if _, err := MarkElderDeceased(st, now.Add(72*time.Hour), "E013"); err != nil {
		t.Fatal(err)
	}
	if ch.Status != ChainDissolved || ch.HolderElderID != "" {
		t.Fatalf("全部成员病故后链应终止: status=%s holder=%q", ch.Status, ch.HolderElderID)
	}

	// 场景二：中间节点（已完成传递）病故，持权人与位次不变。
	st2 := mustSeed(t)
	ch2 := findChain(st2, "C001")
	recs2, err := MarkElderDeceased(st2, now, "E014")
	if err != nil {
		t.Fatal(err)
	}
	if recs2[0].Result != "unchanged" || ch2.HolderElderID != "E016" {
		t.Fatalf("中间节点病故应 unchanged 且持权人仍 E016: %+v", recs2[0])
	}

	// 场景三：院长选择“链终止”策略 → 任一持权人病故链即终止。
	st3 := mustSeed(t)
	st3.Policy.ChainDeathPolicy = DeathDissolve
	ch3 := findChain(st3, "C001")
	recs3, err := MarkElderDeceased(st3, now, "E016")
	if err != nil {
		t.Fatal(err)
	}
	if ch3.Status != ChainDissolved || recs3[0].Result != "dissolved" {
		t.Fatalf("dissolve 策略下持权人病故应终止链: status=%s rec=%+v", ch3.Status, recs3[0])
	}
}

// 让位链分床：护理校验 + 链履行；病故回退后持权人等级不匹配时拒绝高收费档床。
func TestChainAllocation(t *testing.T) {
	now := fixedNow()
	st := mustSeed(t)
	// E016（3级）承接 B012（3级空床）成功。
	ch, bed, e, err := AllocateViaChain(st, now, "C001", "B012")
	if err != nil {
		t.Fatalf("链分配 B012 应成功: %v", err)
	}
	if ch.Status != ChainFulfilled || bed.Status != BedOccupied || bed.OccupantID != "E016" || e.Status != ElderAdmitted {
		t.Fatal("链分配后状态错误")
	}
	// 已履行的链不能再分配。
	if _, _, _, err := AllocateViaChain(st, now, "C001", "B003"); err == nil {
		t.Fatal("已履行链再次分配应报错")
	}

	// 病故回退后持权人变为 E015（2级）：够不上 B010（3级档），但可承接 B006（2级档）。
	st2 := mustSeed(t)
	if _, err := MarkElderDeceased(st2, now, "E016"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := AllocateViaChain(st2, now, "C001", "B010"); err == nil ||
		!strings.Contains(err.Error(), "够不上") {
		t.Fatalf("2级持权人承接3级床应被护理校验拒绝，实际: %v", err)
	}
	if _, _, _, err := AllocateViaChain(st2, now, "C001", "B006"); err != nil {
		t.Fatalf("2级持权人承接2级床 B006 应成功: %v", err)
	}
}

// 腾床（病故）会把在住老人标记病故并联动链处理。
func TestVacateDeceased(t *testing.T) {
	now := fixedNow()
	st := mustSeed(t)
	// B009 在住 E206（梁守义），与链无关；病故腾床后床空、老人病故。
	bed, err := VacateBed(st, now, "B009", "deceased")
	if err != nil {
		t.Fatal(err)
	}
	if bed.Status != BedVacant || bed.VacatedAt == nil || bed.OccupantID != "" {
		t.Fatal("腾床后床位状态错误")
	}
	if findElder(st, "E206").Status != ElderDeceased {
		t.Fatal("病故腾床的住客应标记病故")
	}
	// 对空床再次腾退应冲突。
	if _, err := VacateBed(st, now, "B009", "discharge"); err == nil {
		t.Fatal("空床再次腾退应报错")
	}
}

// 持久化往返：写入 JSON 文件后重新打开状态一致。
func TestStorePersistenceRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "bedqueue.json")
	s1, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s1.Clock = func() time.Time { return fixedNow() }
	if _, _, err := s1.mutate(func(st *State, now time.Time) (any, error) {
		return registerElder(st, now, RegisterElderInput{Name: "持久化测试", Gender: "女", Age: 77, CareLevel: CareSemi})
	}); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	snap := s2.Snapshot()
	found := false
	for _, e := range snap.Elders {
		if e.Name == "持久化测试" {
			found = true
		}
	}
	if !found {
		t.Fatal("重新打开数据文件后未找到新增老人")
	}
	if len(snap.Chains) != 1 || snap.Chains[0].ID != "C001" {
		t.Fatalf("种子链应随持久化保留，chains=%d", len(snap.Chains))
	}
}

// HTTP 冒烟：路由、匹配报告、登记、静态首页。
func TestHTTPEndpoints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bedqueue.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	store.Clock = func() time.Time { return fixedNow() }
	handler := NewRouter(store)

	get := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := get("/api/state")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state -> %d", rec.Code)
	}
	var snap State
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Beds) != 12 || len(snap.Chains) != 1 {
		t.Fatalf("种子状态数量错误 beds=%d chains=%d", len(snap.Beds), len(snap.Chains))
	}

	req := httptest.NewRequest(http.MethodPost, "/api/beds/B010/match", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("match -> %d body=%s", rec.Code, rec.Body.String())
	}
	var report MatchReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Strict.SelectedID != "" {
		t.Fatal("B010 严格扫描应无候选")
	}
	if len(report.Ladders[OrderCareFirst]) == 0 || len(report.Ladders[OrderTenureFirst]) == 0 {
		t.Fatal("两种放宽阶梯都应返回")
	}

	// 错误路径：给不存在的床匹配 → 404。
	req = httptest.NewRequest(http.MethodPost, "/api/beds/NOPE/match", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在床位应 404，实际 %d", rec.Code)
	}

	// 首页静态资源。
	rec = get("/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "床位轮候") {
		t.Fatalf("GET / 应返回前端首页，code=%d", rec.Code)
	}
}
