package engineadapter

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hexagon-codes/hexclaw/scenarios/k12"
)

func preparedReviewFixtureV1(t *testing.T) (context.Context, []byte, k12.RecognitionLayoutPlanV2, k12.RecognitionLayoutPlanRuntimeV2, k12.RecognitionLayoutReviewBatchAuthorizationRequestV1) {
	t.Helper()
	ctx, page, plan, runtime, batches, _, executor, _ := sourceScheduleFixtureV1(t)
	var members []k12.RecognitionLayoutReviewMemberAuthorizationV1
	for _, batch := range batches {
		members = append(members, batch.Members...)
	}
	runtime.ReviewBatches, executor.runtime.ReviewBatches = nil, nil
	ctx, err := withRecognitionReviewPreparedInputsV1(ctx, page, plan, runtime)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := authorizeRecognitionReviewGroupsV1(ctx, page, plan, runtime, members)
	if err != nil || len(groups) != 1 {
		t.Fatalf("prepare review group: groups=%d err=%v", len(groups), err)
	}
	sealRecognitionReviewPreparedInputsV1(ctx)
	return ctx, page, plan, runtime, groups[0].RecognitionLayoutReviewBatchAuthorizationRequestV1
}

func TestSingleDiagramReviewKeepsPrintedLabelsAndOldAuthorization(t *testing.T) {
	page, base := recognitionLayoutV2DispatchPlan(t, 1)
	scope := &k12.RecognitionImageScopeInputV1{
		Version: k12.RecognitionImageScopeVersionV1, Action: "solve", MessageIntent: "求阴影部分面积",
		SolveInstructionPolicy: k12.RecognitionCurrentSolveInstruction, SourceComparisonPolicy: k12.RecognitionImageSourceComparisonPolicyV3,
	}
	input := k12.RecognitionLayoutPlanInputV2{
		PagePNG: page, Manifest: k12.RecognitionLayoutManifestSuccessV2{InvocationID: base.ManifestInvocationID, ResultDigest: base.ManifestResultDigest},
		Targets:           []k12.RecognitionLayoutManifestTargetV2{{ManifestRef: "manifest_0001", ManifestOrder: 1, Region: base.Targets[0].Region}},
		RecognitionFormat: k12.RecognitionLayoutCompactV4, EnableSourceAdjudication: true, InitialReadMode: k12.RecognitionLayoutManifestWithContentV1,
		ScopeInput: scope, Scope: &k12.RecognitionImageScopeV1{Version: k12.RecognitionImageScopeVersionV1, Source: "inferred", SelectedOrders: []int{1}, Basis: "single"},
	}
	plan, err := k12.BuildRecognitionLayoutPlanV2(input)
	if err != nil {
		t.Fatal(err)
	}
	id := plan.Targets[0].TargetID
	request := k12.RecognitionLayoutReviewBatchAuthorizationRequestV1{PlanDigest: plan.AuthorizedPlanDigest, PhysicalUnit: "layout_review_batch_0001", RecognitionFormat: plan.RecognitionFormat,
		Members: []k12.RecognitionLayoutReviewMemberAuthorizationV1{{AuthorizationID: "member-" + id, AuthorizationDigest: recognitionLayoutV2TestDigest(id), CandidateID: id, ReviewRound: 1}}}
	oldPrompt, err := buildRecognitionReviewPromptV1(plan.Targets)
	if err != nil {
		t.Fatal(err)
	}
	image, prompt, current, err := recognitionReviewRequestV1(page, plan, request)
	if err != nil || prompt == oldPrompt || !strings.Contains(prompt, "印刷标注") || strings.Contains(prompt, scope.MessageIntent) {
		t.Fatalf("diagram review needs literal labels without leaking the instruction, err=%v", err)
	}
	old := current
	old.PromptDigest = recognitionInitialReadDigestV1([]byte(oldPrompt))
	old.InputDigest, err = k12.RecognitionLayoutReviewBatchInputDigestV1(old)
	if err != nil {
		t.Fatal(err)
	}
	rebuiltImage, rebuilt, got, err := recognitionReviewRequestV1(page, plan, old)
	if err != nil || rebuilt != oldPrompt || !bytes.Equal(rebuiltImage, image) || !reflect.DeepEqual(got, old) {
		t.Fatal("existing review authorization changed")
	}
}

func TestRecognitionReviewPreparedInputV1ReusesExactAuthorizedBytes(t *testing.T) {
	ctx, page, plan, runtime, request := preparedReviewFixtureV1(t)
	wantImage, wantPrompt, wantRequest, err := recognitionReviewRequestV1(page, plan, request)
	if err != nil {
		t.Fatal(err)
	}
	image, prompt, actual, reused, err := recognitionReviewExecutionInputV1(ctx, page, plan, runtime, request)
	if err != nil || !reused || !bytes.Equal(image, wantImage) || prompt != wantPrompt || !reflect.DeepEqual(actual, wantRequest) {
		t.Fatalf("authorized input was not reused exactly: reused=%v err=%v", reused, err)
	}
	image[0] ^= 0xff
	actual.Members[0].CandidateID = "changed-consumer-copy"
	image, prompt, actual, reused, err = recognitionReviewExecutionInputV1(ctx, page, plan, runtime, request)
	if err != nil || !reused || !bytes.Equal(image, wantImage) || prompt != wantPrompt || !reflect.DeepEqual(actual, wantRequest) {
		t.Fatal("consumer mutation changed another read of the frozen input")
	}
	if err := rememberRecognitionReviewPreparedInputV1(ctx, request, wantImage, wantPrompt); !errors.Is(err, k12.ErrRecognitionLayoutPlanV2Unauthorized) {
		t.Fatal("dispatch-stage input map remained writable")
	}
}

func TestRecognitionReviewPreparedInputV1RejectsSourceAndInputDrift(t *testing.T) {
	for _, scenario := range []string{"page", "plan target", "request target", "owner", "parent", "image bytes", "prompt", "input digest"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, page, plan, runtime, request := preparedReviewFixtureV1(t)
			prepared := ctx.Value(recognitionReviewPreparedInputKeyV1{}).(*recognitionReviewPreparedInputsV1)
			switch scenario {
			case "page":
				page = append([]byte(nil), page...)
				page[len(page)-1] ^= 0xff
			case "plan target":
				plan.Targets = append([]k12.RecognitionLayoutTargetV2(nil), plan.Targets...)
				plan.Targets[0].Region.X++
			case "request target":
				request.Members = append([]k12.RecognitionLayoutReviewMemberAuthorizationV1(nil), request.Members...)
				request.Members[0].CandidateID = plan.Targets[1].TargetID
			case "owner":
				runtime.Header.AgentName = "another-owner"
			case "parent":
				runtime.Header.ParentInvocationID = "another-task"
			case "image bytes":
				input := prepared.inputs[request.PhysicalUnit]
				input.image[0] ^= 0xff
			case "prompt":
				input := prepared.inputs[request.PhysicalUnit]
				input.prompt += "changed"
				prepared.inputs[request.PhysicalUnit] = input
			case "input digest":
				request.InputDigest = recognitionInitialReadDigestV1([]byte("changed-input"))
			}
			image, prompt, _, reused, err := recognitionReviewExecutionInputV1(ctx, page, plan, runtime, request)
			if !errors.Is(err, k12.ErrRecognitionLayoutPlanV2Unauthorized) || reused || len(image) != 0 || prompt != "" {
				t.Fatalf("changed source was reused or silently rebuilt: reused=%v err=%v", reused, err)
			}
		})
	}
}

func TestRecognitionReviewPreparedInputV1KeepsLegacyAndRecoveryConstruction(t *testing.T) {
	ctx, page, plan, runtime, request := preparedReviewFixtureV1(t)
	wantImage, wantPrompt, wantRequest, err := recognitionReviewRequestV1(page, plan, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"legacy", "recovery without memory", "recovery with existing authorization"} {
		t.Run(scenario, func(t *testing.T) {
			current, currentRuntime := ctx, runtime
			switch scenario {
			case "legacy":
				currentRuntime.Header.ExecutionPolicy = ""
			case "recovery without memory":
				current = context.Background()
			case "recovery with existing authorization":
				current, err = withRecognitionReviewPreparedInputsV1(context.Background(), page, plan, runtime)
				if err != nil {
					t.Fatal(err)
				}
				sealRecognitionReviewPreparedInputsV1(current)
			}
			image, prompt, actual, reused, err := recognitionReviewExecutionInputV1(current, page, plan, currentRuntime, request)
			if err != nil || reused || !bytes.Equal(image, wantImage) || prompt != wantPrompt || !reflect.DeepEqual(actual, wantRequest) {
				t.Fatalf("original construction changed: reused=%v err=%v", reused, err)
			}
		})
	}
}
