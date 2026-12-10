import { render, screen, fireEvent } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Badge, Collapsible, Pagination, Tabs } from "./ui";

describe("ui primitives", () => {
  it("renders badge label", () => {
    render(<Badge kind="ok">可关联</Badge>);
    expect(screen.getByText("可关联")).toHaveClass("badge", "ok");
  });

  it("switches tabs", () => {
    const onChange = vi.fn();
    render(
      <Tabs
        value="user"
        onChange={onChange}
        items={[
          { value: "user", label: "用户会话" },
          { value: "scheduled", label: "定时任务" },
        ]}
      />,
    );
    fireEvent.click(screen.getByText("定时任务"));
    expect(onChange).toHaveBeenCalledWith("scheduled");
  });

  it("jumps to the page typed by the user", () => {
    const onChange = vi.fn();
    render(<Pagination page={1} size={20} total={200} onChange={onChange} />);
    // 第 1 / 10 页；输入 7 并回车应跳到第 7 页
    const input = screen.getByPlaceholderText("1");
    fireEvent.change(input, { target: { value: "7" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onChange).toHaveBeenCalledWith(7);
  });

  it("clamps an out-of-range page jump", () => {
    const onChange = vi.fn();
    render(<Pagination page={2} size={20} total={60} onChange={onChange} />);
    // 共 3 页，输入 99 应收敛到最后一页
    const input = screen.getByPlaceholderText("2");
    fireEvent.change(input, { target: { value: "99" } });
    fireEvent.click(screen.getByText("跳转"));
    expect(onChange).toHaveBeenCalledWith(3);
  });

  it("keeps short text uncollapsed and folds long text", () => {
    const { rerender } = render(<Collapsible text="短消息" />);
    expect(screen.queryByText(/展开全文/)).toBeNull();
    rerender(<Collapsible text={"很长的内容".repeat(100)} />);
    expect(screen.getByText(/展开全文/)).toBeTruthy();
    fireEvent.click(screen.getByText(/展开全文/));
    expect(screen.getByText("收起")).toBeTruthy();
  });
});
