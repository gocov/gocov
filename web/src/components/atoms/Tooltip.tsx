import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import "./Tooltip.css";

/** The closest the bubble comes to an edge of the viewport, in px (`--space-1`). */
const EDGE = 8;

/**
 * A short hint on hover or keyboard focus. It wraps non-interactive content
 * in a button: the focus stop that brings a keyboard to the hint then has a
 * role, and takes its name from the content — an icon on its own needs a
 * `label`. Never wrap a link or a control: it is a focus stop already, and a
 * button cannot contain one.
 *
 * The hint stays while the pointer is on the bubble, and Escape puts it away
 * until the next hover or focus (WCAG 1.4.13). Hidden, the bubble is still
 * what describes the anchor. It sits centred above the anchor, moved sideways
 * only as far as keeps it inside the viewport. It is positioned inside its
 * parent, so a container that clips its overflow clips the bubble too.
 */
export function Tooltip({ text, children }: { text: string; children: ReactNode }) {
  const id = useId();
  const root = useRef<HTMLSpanElement>(null);
  const bubble = useRef<HTMLSpanElement>(null);
  const [open, setOpen] = useState(false);
  const [shift, setShift] = useState(0);
  // What asked for the hint and has not let go. It outlasts whichever of the
  // two ends first, and after Escape only a new hover or focus brings it back.
  const held = useRef({ hover: false, focus: false });

  useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      if (!root.current || !bubble.current) return;
      const anchor = root.current.getBoundingClientRect();
      const centre = anchor.left + anchor.width / 2;
      const half = bubble.current.getBoundingClientRect().width / 2;
      const last = document.documentElement.clientWidth - EDGE - half;
      // On a screen narrower than the bubble, its start is what stays in view.
      setShift(Math.round(Math.max(EDGE + half, Math.min(centre, last)) - centre));
    };
    place();
    window.addEventListener("resize", place);
    return () => window.removeEventListener("resize", place);
  }, [open, text]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // Nothing holds it any more: hidden under the pointer, the bubble may
      // never report that the pointer left.
      held.current = { hover: false, focus: false };
      setOpen(false);
    };
    // On the document: a hint that is only hovered has the focus elsewhere.
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open]);

  return (
    <span
      className="Tooltip"
      ref={root}
      onMouseEnter={() => {
        held.current.hover = true;
        setOpen(true);
      }}
      onMouseLeave={() => {
        held.current.hover = false;
        if (!held.current.focus) setOpen(false);
      }}
    >
      <button
        type="button"
        className="Tooltip__anchor"
        aria-describedby={id}
        onFocus={(e) => {
          // A click focuses the button as well; only a keyboard's focus asks for the hint.
          if (!e.currentTarget.matches(":focus-visible")) return;
          held.current.focus = true;
          setOpen(true);
        }}
        onBlur={() => {
          held.current.focus = false;
          if (!held.current.hover) setOpen(false);
        }}
      >
        {children}
      </button>
      <span
        className="Tooltip__bubble"
        role="tooltip"
        id={id}
        ref={bubble}
        hidden={!open}
        style={shift === 0 ? undefined : { left: `calc(50% + ${shift}px)` }}
      >
        {text}
      </span>
    </span>
  );
}
