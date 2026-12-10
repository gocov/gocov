import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Icon } from "./Icon";
import { Tooltip } from "./Tooltip";

afterEach(() => vi.restoreAllMocks());

/** One tooltip, its two parts, and a user whose pointer and focus carry over between steps. */
function setup() {
  render(<Tooltip text="Statement-weighted across the workspace">Coverage</Tooltip>);
  return {
    user: userEvent.setup(),
    anchor: screen.getByRole("button", { name: "Coverage" }),
    // In the document all along; it is on show only while asked for.
    tip: screen.getByRole("tooltip", { hidden: true }),
  };
}

test("its anchor is a button, named by what it wraps and described by the hint", () => {
  const { anchor, tip } = setup();
  expect(tip).toHaveTextContent("Statement-weighted across the workspace");
  // Not on show, and the anchor's description all the same.
  expect(tip).not.toBeVisible();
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

test("the hint shows while the pointer is on the anchor", async () => {
  const { user, anchor, tip } = setup();
  await user.hover(anchor);
  expect(tip).toBeVisible();
  expect(screen.getByRole("tooltip")).toBe(tip);
  await user.unhover(anchor);
  expect(tip).not.toBeVisible();
});

test("the hint shows while a keyboard's focus is on the anchor", async () => {
  const { user, tip } = setup();
  await user.tab();
  expect(tip).toBeVisible();
  await user.tab();
  expect(tip).not.toBeVisible();
});

test("the pointer can move from the anchor onto the hint", async () => {
  const { user, anchor, tip } = setup();
  await user.hover(anchor);
  await user.hover(tip);
  expect(tip).toBeVisible();
  await user.unhover(tip);
  expect(tip).not.toBeVisible();
});

test("Escape hides the hint under a pointer that stays, until the next hover", async () => {
  const { user, anchor, tip } = setup();
  await user.hover(anchor);
  await user.keyboard("{Escape}");
  expect(tip).not.toBeVisible();
  expect(anchor).toHaveAccessibleDescription("Statement-weighted across the workspace");

  await user.unhover(anchor);
  await user.hover(anchor);
  expect(tip).toBeVisible();
});

test("Escape hides the hint on an anchor that keeps the focus, until the next focus", async () => {
  const { user, anchor, tip } = setup();
  await user.tab();
  await user.keyboard("{Escape}");
  expect(tip).not.toBeVisible();
  expect(anchor).toHaveFocus();

  await user.tab();
  await user.tab({ shift: true });
  expect(anchor).toHaveFocus();
  expect(tip).toBeVisible();
});

test("the hint outlasts whichever of the hover and the focus ends first", async () => {
  const { user, anchor, tip } = setup();
  await user.tab();
  await user.hover(anchor);
  await user.unhover(anchor);
  expect(tip).toBeVisible();

  await user.hover(anchor);
  await user.tab();
  expect(anchor).not.toHaveFocus();
  expect(tip).toBeVisible();

  await user.unhover(anchor);
  expect(tip).not.toBeVisible();
});

test("dismissed under both, the hint does not come back when only one of them ends", async () => {
  const { user, anchor, tip } = setup();
  await user.tab();
  await user.hover(anchor);
  await user.keyboard("{Escape}");
  await user.unhover(anchor);
  expect(anchor).toHaveFocus();
  expect(tip).not.toBeVisible();
});

test("a hover that Escape dismissed does not hold a later focus's hint open", async () => {
  const { user, anchor, tip } = setup();
  await user.hover(anchor);
  await user.hover(tip);
  // The bubble goes from under the pointer, and nothing says the pointer left.
  await user.keyboard("{Escape}");
  await user.tab();
  expect(tip).toBeVisible();
  await user.tab();
  expect(tip).not.toBeVisible();
});

// jsdom lays nothing out, so the boxes are given: a 220px bubble over an
// anchor at `left`, `width` wide, in a viewport `viewport` wide.
test.each([
  // The upload page's chip on a phone: centred, the bubble would start at -6px.
  { name: "at the left margin of a phone", viewport: 375, left: 16, width: 176, style: "calc(50% + 14px)" },
  { name: "at the right margin of a phone", viewport: 360, left: 328, width: 16, style: "calc(50% - 94px)" },
  { name: "where there is room", viewport: 1280, left: 600, width: 80, style: "" },
])("the bubble stays inside the viewport $name", async ({ viewport, left, width, style }) => {
  vi.spyOn(document.documentElement, "clientWidth", "get").mockReturnValue(viewport);
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    return this.getAttribute("role") === "tooltip" ? new DOMRect(0, 0, 220, 40) : new DOMRect(left, 100, width, 18);
  });
  const { user, anchor, tip } = setup();
  await user.hover(anchor);
  expect(tip.style.left).toBe(style);
});
