import { X } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { StatusBadge } from "./ui";

/**
 * Entity-bound success/failure strip. Keep results next to the acted-on entity.
 */
export function ResultStrip({
  tone = "info",
  status,
  children,
  dismissAfterMs = 0,
  dismissLabel = "Dismiss",
}: {
  tone?: "info" | "error" | "success";
  /** @deprecated Prefer `tone`. Kept for call sites that pass semantic status. */
  status?: string | boolean;
  children: ReactNode;
  /** 正数表示提示在该时长后自动收起；错误状态通常应保持显示。 */
  dismissAfterMs?: number;
  dismissLabel?: string;
}) {
  const [visible, setVisible] = useState(true);
  useEffect(() => {
    setVisible(true);
    if (dismissAfterMs <= 0) return;
    const timer = window.setTimeout(() => setVisible(false), dismissAfterMs);
    return () => window.clearTimeout(timer);
  }, [dismissAfterMs]);
  if (!visible) return null;

  const resolvedTone: "info" | "error" | "success" =
    tone !== "info"
      ? tone
      : status === "error" || status === "failed"
        ? "error"
        : status === "success"
          ? "success"
          : "info";
  const className = [
    "result-strip",
    resolvedTone === "error"
      ? "result-strip-error"
      : resolvedTone === "success"
        ? "result-strip-success"
        : "result-strip-info",
  ].join(" ");
  const badgeValue =
    status !== undefined ? status : resolvedTone === "info" ? undefined : resolvedTone;
  return (
    <div className={className} role="status">
      {badgeValue !== undefined ? <StatusBadge value={badgeValue} /> : null}
      {typeof children === "string" || typeof children === "number" ? (
        <span>{children}</span>
      ) : (
        children
      )}
      {dismissAfterMs > 0 ? (
        <button
          type="button"
          className="result-strip-dismiss"
          aria-label={dismissLabel}
          title={dismissLabel}
          onClick={() => setVisible(false)}
        >
          <X size={14} aria-hidden="true" />
        </button>
      ) : null}
    </div>
  );
}
