package media

import (
	"strings"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/runpolicy"
	promptview "github.com/GatewayJ/lark-bridge-agent-sdk/internal/presentation/prompt"
)

var defaultPolicy = AttachmentPolicyOptions{
	MaxCount:      10,
	MaxBytes:      100 * 1024 * 1024,
	MaxFileBytes:  25 * 1024 * 1024,
	ImageMaxBytes: 25 * 1024 * 1024,
}

var imageMIMEExt = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
	"image/gif":  "gif",
}

var mimeExt = map[string]string{
	"image/jpeg":       "jpg",
	"image/png":        "png",
	"image/webp":       "webp",
	"image/gif":        "gif",
	"application/pdf":  "pdf",
	"application/zip":  "zip",
	"text/plain":       "txt",
	"text/markdown":    "md",
	"application/json": "json",
}

func NormalizeAttachments(candidates []AttachmentCandidate, options AttachmentPolicyOptions) []NormalizedAttachment {
	budget := attachmentBudget{policy: normalizePolicy(options)}
	out := make([]NormalizedAttachment, 0, len(candidates))
	for _, candidate := range candidates {
		out = append(out, budget.normalize(candidate))
	}
	return out
}

type attachmentBudget struct {
	policy AttachmentPolicyOptions
	count  int
	bytes  int64
}

func (b *attachmentBudget) normalize(candidate AttachmentCandidate) NormalizedAttachment {
	base := NormalizedAttachment{AttachmentCandidate: candidate, Path: candidate.AbsPath, Requiredness: normalizeRequiredness(candidate.Requiredness)}
	if decision, reason, ok := earlyDecision(candidate); ok {
		base.Decision, base.RejectionReason = decision, reason
		return base
	}
	switch {
	case b.count >= b.policy.MaxCount:
		return reject(base, "too-many-attachments")
	case candidate.Size > b.policy.MaxFileBytes:
		return reject(base, "file-too-large")
	case candidate.Kind == AttachmentKindImage && candidate.Size > b.policy.ImageMaxBytes:
		return reject(base, "image-too-large")
	case candidate.Size > b.policy.MaxBytes-b.bytes:
		return reject(base, "run-too-large")
	}
	b.count++
	b.bytes += candidate.Size
	base.Decision = AttachmentAccepted
	return base
}

func SafeExtensionForMIME(mime string) string {
	if ext, ok := mimeExt[strings.ToLower(mime)]; ok {
		return ext
	}
	return "bin"
}

func ToPolicyAttachment(attachment NormalizedAttachment) runpolicy.AgentAttachment {
	return runpolicy.AgentAttachment{
		Kind:            string(attachment.Kind),
		Requiredness:    runpolicy.AttachmentRequiredness(attachment.Requiredness),
		Decision:        runpolicy.AttachmentDecision(attachment.Decision),
		RejectionReason: attachment.RejectionReason,
		OriginalName:    attachment.OriginalName,
		Size:            attachment.Size,
		Hash:            attachment.Hash,
		Path:            attachment.AbsPath,
	}
}

func ToPolicyAttachments(attachments []NormalizedAttachment) []runpolicy.AgentAttachment {
	out := make([]runpolicy.AgentAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, ToPolicyAttachment(attachment))
	}
	return out
}

func ToPromptAttachment(attachment NormalizedAttachment) promptview.BridgePromptAttachment {
	return promptview.BridgePromptAttachment{
		Path:            attachment.AbsPath,
		Kind:            string(attachment.Kind),
		Hash:            attachment.Hash,
		Size:            attachment.Size,
		MIME:            attachment.MIME,
		SourceMessageID: attachment.SourceMessageID,
		Requiredness:    string(attachment.Requiredness),
		Decision:        string(attachment.Decision),
		RejectionReason: attachment.RejectionReason,
	}
}

func ToPromptAttachments(attachments []NormalizedAttachment) []promptview.BridgePromptAttachment {
	out := make([]promptview.BridgePromptAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, ToPromptAttachment(attachment))
	}
	return out
}

func normalizePolicy(options AttachmentPolicyOptions) AttachmentPolicyOptions {
	policy := defaultPolicy
	if options.MaxCount > 0 {
		policy.MaxCount = options.MaxCount
	}
	if options.MaxBytes > 0 {
		policy.MaxBytes = options.MaxBytes
	}
	if options.MaxFileBytes > 0 {
		policy.MaxFileBytes = options.MaxFileBytes
	}
	if options.ImageMaxBytes > 0 {
		policy.ImageMaxBytes = options.ImageMaxBytes
	}
	return policy
}

func earlyDecision(candidate AttachmentCandidate) (AttachmentDecision, string, bool) {
	switch candidate.Kind {
	case AttachmentKindSticker:
		return AttachmentSkipped, "sticker", true
	case AttachmentKindAudio, AttachmentKindVideo:
		return AttachmentSkipped, "unsupported-kind", true
	case AttachmentKindImage:
		if _, ok := imageMIMEExt[strings.ToLower(candidate.MIME)]; !ok {
			return AttachmentRejected, "unsupported-image-mime", true
		}
	}
	return "", "", false
}

func reject(base NormalizedAttachment, reason string) NormalizedAttachment {
	base.Decision = AttachmentRejected
	base.RejectionReason = reason
	return base
}

func normalizeRequiredness(value AttachmentRequiredness) AttachmentRequiredness {
	if value == AttachmentRequired {
		return AttachmentRequired
	}
	return AttachmentOptional
}
