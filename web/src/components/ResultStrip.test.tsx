import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { ResultStrip } from "./ResultStrip";

describe("ResultStrip", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("hides an informational result after its reading time", () => {
    render(
      <I18nProvider>
        <ResultStrip tone="success" dismissAfterMs={3000} dismissLabel="关闭">
          已同步
        </ResultStrip>
      </I18nProvider>,
    );

    act(() => vi.advanceTimersByTime(2999));
    expect(screen.getByRole("status")).toHaveTextContent("已同步");
    act(() => vi.advanceTimersByTime(1));
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("lets the user dismiss the result immediately", () => {
    render(
      <I18nProvider>
        <ResultStrip tone="success" dismissAfterMs={3000} dismissLabel="关闭">
          已同步
        </ResultStrip>
      </I18nProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "关闭" }));
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });
});
