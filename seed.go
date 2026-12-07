package main

import "time"

// Seed 构造一套可直接演示全部规则的院方数据。
// 时间均以 now 为基准用绝对时长偏移，避免时区/夏令时导致天数漂移。
//
// 演示剧本（now ≈ 2026-12）：
//   - 普通队列里登记多年的老人护理等级多为 1~2 级；
//   - 几位 3 级（失能）老人是近一年内新登记的；
//   - 3 号楼 301-2（B010，3 级收费档）已空 46 天（超过 30 天久置阈值）：
//     严格扫描下，前面的低等级老人全部“等级够不上”被跳过且位次保留，
//     而唯一等级匹配的几位又登记不满一年（院方严格年限门槛 365 天）→ 无人合适；
//   - 院长若选“等级优先”，放宽一档后首位命中第 1 位的周淑珍（多年被等级跳过）；
//     若选“年限优先”，年限降到约半年时首位命中第 11 位的韩秀英（3 级、登记 200 天）；
//   - 另有一条 王建国 → 王秀兰 → 王桂芳 → 王志强 的兄弟姐妹让位链（C001），
//     可演示追加传递、病故回退/终止、链权分床。
func Seed(now time.Time) *State {
	st := &State{
		Counters: map[string]int{"E": 207, "B": 12, "C": 0},
		Policy:   DefaultPolicy(),
		Elders:   []*Elder{},
		Beds:     []*Bed{},
		Chains:   []*YieldChain{},
		Events:   []*Event{},
	}

	day := 24 * time.Hour
	reg := func(daysAgo int) time.Time { return now.Add(-time.Duration(daysAgo) * day) }

	// ---------- 普通轮候老人 E001..E012（按登记日先后即队列位次） ----------
	type seedElder struct {
		id, name, gender, phone, fam, rel string
		age, care, days                   int
	}
	waiters := []seedElder{
		{"E001", "周淑珍", "女", "13800010001", "周明", "儿子", 84, CareSemi, 1520},
		{"E002", "吴德山", "男", "13800010002", "吴萍", "女儿", 89, CareSelf, 1460},
		{"E003", "郑桂兰", "女", "13800010003", "郑海", "儿子", 82, CareSemi, 1300},
		{"E004", "冯国栋", "男", "13800010004", "冯丽", "女儿", 87, CareSelf, 1250},
		{"E005", "陈玉兰", "女", "13800010005", "陈强", "儿子", 85, CareSemi, 1180},
		{"E006", "褚卫民", "男", "13800010006", "褚燕", "女儿", 90, CareSelf, 1000},
		{"E007", "蒋桂英", "女", "13800010007", "蒋涛", "儿子", 83, CareSemi, 900},
		{"E008", "韩秀英", "女", "13800010008", "韩磊", "儿子", 79, CareFull, 200},
		{"E009", "杨德海", "男", "13800010009", "杨静", "女儿", 81, CareFull, 120},
		{"E010", "朱巧云", "女", "13800010010", "朱军", "儿子", 78, CareFull, 45},
		{"E011", "秦永祥", "男", "13800010011", "秦雪", "女儿", 86, CareSemi, 60},
		{"E012", "尤翠华", "女", "13800010012", "尤峰", "儿子", 80, CareSelf, 20},
	}
	for _, w := range waiters {
		r := reg(w.days)
		st.Elders = append(st.Elders, &Elder{
			ID: w.id, Name: w.name, Gender: w.gender, Age: w.age, CareLevel: w.care,
			Phone: w.phone, FamilyName: w.fam, FamilyRelation: w.rel,
			RegisteredAt: r, FirstRegisteredAt: r, Status: ElderWaiting, CreatedAt: r,
		})
	}

	// ---------- 让位链家族成员 E013..E016（均登记满一年） ----------
	chainFamily := []seedElder{
		{"E013", "王建国", "男", "13800010013", "王浩", "儿子", 88, CareFull, 1100}, // 链首/发起人
		{"E014", "王秀兰", "女", "13800010014", "王建国", "兄妹", 85, CareSemi, 800}, // 第一受让人
		{"E015", "王桂芳", "女", "13800010015", "王秀兰", "姐妹", 82, CareSemi, 700}, // 第二受让人
		{"E016", "王志强", "男", "13800010016", "王桂芳", "姐弟", 80, CareFull, 500}, // 当前持权人
	}
	for _, w := range chainFamily {
		r := reg(w.days)
		st.Elders = append(st.Elders, &Elder{
			ID: w.id, Name: w.name, Gender: w.gender, Age: w.age, CareLevel: w.care,
			Phone: w.phone, FamilyName: w.fam, FamilyRelation: w.rel,
			RegisteredAt: r, FirstRegisteredAt: r, Status: ElderWaiting, CreatedAt: r,
		})
	}

	// ---------- 在住老人 E201..E207 与床位 ----------
	type seedBed struct {
		id, code, room  string
		tier, fee       int
		occID, occName  string
		occGender       string
		occAge, occCare int
		vacantDaysAgo   int // 0 表示在住
	}
	beds := []seedBed{
		{"B001", "1号楼-101-1", "1号楼101（单人间）", CareSelf, 3200, "E201", "黄秀珍", "女", 88, CareFull, 0},
		{"B002", "1号楼-101-2", "1号楼101（单人间）", CareSelf, 3000, "E202", "徐长顺", "男", 91, CareSemi, 0},
		{"B003", "1号楼-102-1", "1号楼102（双人间）", CareSelf, 2800, "", "", "", 0, 0, 12},
		{"B004", "1号楼-102-2", "1号楼102（双人间）", CareSelf, 2700, "E203", "马桂英", "女", 84, CareSemi, 0},
		{"B005", "2号楼-201-1", "2号楼201（多人间）", CareSemi, 3900, "E204", "高建国", "男", 83, CareFull, 0},
		{"B006", "2号楼-201-2", "2号楼201（多人间）", CareSemi, 3700, "", "", "", 0, 0, 8},
		{"B007", "2号楼-202-1", "2号楼202（多人间）", CareSemi, 3600, "E205", "罗玉梅", "女", 87, CareSelf, 0},
		{"B008", "2号楼-202-2", "2号楼202（多人间）", CareSemi, 3500, "", "", "", 0, 0, 20},
		{"B009", "3号楼-301-1", "3号楼301（护理间）", CareFull, 5600, "E206", "梁守义", "男", 89, CareSemi, 0},
		{"B010", "3号楼-301-2", "3号楼301（护理间）", CareFull, 5400, "", "", "", 0, 0, 46}, // 僵局床
		{"B011", "3号楼-302-1", "3号楼302（护理间）", CareFull, 5200, "E207", "宋美华", "女", 82, CareSemi, 0},
		{"B012", "3号楼-302-2", "3号楼302（护理间）", CareFull, 5100, "", "", "", 0, 0, 3},
	}
	for _, b := range beds {
		bed := &Bed{
			ID: b.id, Code: b.code, Room: b.room, Tier: b.tier, FeeMonthly: b.fee,
			CreatedAt: reg(400),
		}
		if b.occID != "" {
			bed.Status = BedOccupied
			bed.OccupantID = b.occID
			r := reg(2000)
			st.Elders = append(st.Elders, &Elder{
				ID: b.occID, Name: b.occName, Gender: b.occGender, Age: b.occAge, CareLevel: b.occCare,
				RegisteredAt: r, FirstRegisteredAt: r, Status: ElderAdmitted, AdmittedBedID: b.id, CreatedAt: r,
			})
		} else {
			bed.Status = BedVacant
			v := reg(b.vacantDaysAgo)
			bed.VacatedAt = &v
		}
		st.Beds = append(st.Beds, bed)
	}

	// ---------- 历史审计事件（时间倒序无关，seq 递增） ----------
	addHistoricalEvent(st, reg(420), "system", "床位轮候工具启用", "导入全院老人轮候名单与 12 张床位台账，规则与审计口径同步上线。", nil)
	addHistoricalEvent(st, reg(90), "allocation_confirmed", "床位分配：梁守义 → 3号楼-301-1", "按当时队列匹配入住，审计记录留存。", map[string]any{"bed_id": "B009", "elder_id": "E206"})
	addHistoricalEvent(st, reg(46), "bed_vacated", "床位空出：3号楼-301-2", "原住客病故腾床；此后按规则扫描，始终无严格条件下的合适人选。", map[string]any{"bed_id": "B010", "reason": "deceased"})
	addHistoricalEvent(st, reg(20), "bed_vacated", "床位空出：2号楼-202-2", "原住客出院离院。", map[string]any{"bed_id": "B008", "reason": "discharge"})
	addHistoricalEvent(st, reg(12), "bed_vacated", "床位空出：1号楼-102-1", "原住客出院离院。", map[string]any{"bed_id": "B003", "reason": "discharge"})
	addHistoricalEvent(st, reg(8), "bed_vacated", "床位空出：2号楼-201-2", "原住客出院离院。", map[string]any{"bed_id": "B006", "reason": "discharge"})
	addHistoricalEvent(st, reg(3), "bed_vacated", "床位空出：3号楼-302-2", "原住客出院离院。", map[string]any{"bed_id": "B012", "reason": "discharge"})
	addHistoricalEvent(st, reg(1), "policy_updated", "院方策略确认", "空床久置阈值 30 天；严格匹配登记年限门槛 365 天；放宽顺序与链病故策略由院长在策略页维护。", map[string]any{"policy": st.Policy})

	// ---------- 演示让位链 C001：E013 → E014 → E015 → E016 ----------
	if _, err := CreateChain(st, now, CreateChainInput{GrantorID: "E013", RecipientID: "E014", Relation: "兄妹"}); err != nil {
		panic(err)
	}
	if _, err := AddChainLink(st, now, "C001", "E015", "姐妹"); err != nil {
		panic(err)
	}
	if _, err := AddChainLink(st, now, "C001", "E016", "姐弟"); err != nil {
		panic(err)
	}

	return st
}
