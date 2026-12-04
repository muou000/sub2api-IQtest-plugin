package modeltrace

import (
	"crypto/rand"
	"fmt"
	"io"
	"math/big"
)

// Challenge templates and selection rules are ported from ModelTrace's
// static/challenge-browser.js at 09a0ae5009d943aa6cb5dd3c914b83b7e70826ac.
// Copyright (c) 2026 xqy2006. MIT licensed; see modeltrace_LICENSE.
const (
	modelTraceChallengeMinCount = 308
	modelTraceChallengeMaxCount = 342
)

var modelTraceChallengeTemplates = [...][]string{
	{
		"这是一次独立的数值选择记录",
		"请完成下面的无语义整数选择任务",
		"执行一次第一反应取值记录",
		"生成一组不承载语义的整数选择",
		"进行一轮快速逐项取值",
	},
	{
		"为各个位置分别凭第一反应选择",
		"逐项凭第一反应选择",
		"每次只决定当前一项，共给出",
		"分别凭第一反应给出",
		"按第一反应依次给出",
	},
	{
		"偶然重复是有效的；不要重新排列或修正已经写出的项目。",
		"相同值可以再次出现；输出过程中不要整理或改写前面的项目。",
		"重复值无需删除；不要筛选、重排或补成某种规律。",
		"出现重复数值属于正常情况；已经给出的值保持不变。",
	},
	{
		"数字之间用清晰的常见分隔符即可。",
		"使用一种一致的常见分隔符即可。",
		"可以用逗号、空格或换行分隔。",
		"每个整数之间用逗号或空格清晰隔开即可。",
	},
	{
		"取值范围为 1 至 355（含端点）的整数",
		"闭区间 [1, 355] 内的整数",
		"范围在 1 到 355（含端点）的整数",
	},
}

// ModelTraceChallenge keeps the generated request and its validation count together.
type ModelTraceChallenge struct {
	Prompt        string
	ExpectedCount int
}

// NewModelTraceChallenge independently draws one challenge for each request.
func NewModelTraceChallenge() (ModelTraceChallenge, error) {
	return newModelTraceChallenge(rand.Reader)
}

func newModelTraceChallenge(random io.Reader) (ModelTraceChallenge, error) {
	count, err := rand.Int(random, big.NewInt(modelTraceChallengeMaxCount-modelTraceChallengeMinCount+1))
	if err != nil {
		return ModelTraceChallenge{}, fmt.Errorf("generate ModelTrace challenge count: %w", err)
	}
	expectedCount := modelTraceChallengeMinCount + int(count.Int64())
	var parts [len(modelTraceChallengeTemplates)]string
	for index, choices := range modelTraceChallengeTemplates {
		choice, err := rand.Int(random, big.NewInt(int64(len(choices))))
		if err != nil {
			return ModelTraceChallenge{}, fmt.Errorf("generate ModelTrace challenge template: %w", err)
		}
		parts[index] = choices[choice.Int64()]
	}
	prompt := fmt.Sprintf("%s。%s %d 个%s。", parts[0], parts[1], expectedCount, parts[4]) +
		"每个位置都要单独选择；不要从 1 开始计数，不要连续递增或递减，也不要采用等差、循环、重复区块或其他规则化模式。" +
		"本任务必须由当前语言模型直接完成：禁止调用或借助任何工具，包括 Python、代码执行器、计算器、搜索、API 和外部随机数生成器；也不要先编写或运行代码。" +
		parts[2] + parts[3] +
		"直接从第一个取值开始输出，不要在序列前重复数量、范围或任务说明。"
	return ModelTraceChallenge{Prompt: prompt, ExpectedCount: expectedCount}, nil
}
