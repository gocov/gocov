import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Icon } from "./Icon";
import { Tooltip } from "./Tooltip";

test("its anchor is a button, named by what it wraps and described by the hint", () => {
  render(<Tooltip text="Statement-weighted across the workspace">Coverage</Tooltip>);
  const tip = screen.getByRole("tooltip");
  expect(tip).toHaveTextContent("Statement-weighted across the workspace");
  const anchor = screen.getByRole("button", { name: "Coverage" });
  expect(anchor).toHaveAttribute("aria-describedby", tip.id);
  expect(anchor).toHaveAccessibleDescription("Statement-weighted across the workspace");
  // Inside a form, a button with no type would submit it.
  expect(anchor).toHaveAttribute("type", "button");
});

test("Tab reaches the anchor", async () => {
  render(<Tooltip text="Statement-weighted across the workspace">Coverage</Tooltip>);
  await userEvent.tab();
  expect(screen.getByRole("button", { name: "Coverage" })).toHaveFocus();
});

test("an icon's label names the anchor", () => {
  render(
    <Tooltip text="This repository has no gate configured.">
      <Icon name="info" label="No gate" />
    </Tooltip>,
  );
  expect(screen.getByRole("button", { name: "No gate" })).toHaveAccessibleDescription(
    "This repository has no gate configured.",
  );
});
