import { useId, type ReactNode } from "react";
import "./Tooltip.css";

/**
 * A short hint on hover or keyboard focus. It wraps non-interactive content
 * in a button: the focus stop that brings a keyboard to the hint then has a
 * role, and takes its name from the content — an icon on its own needs a
 * `label`. Never wrap a link or a control: it is a focus stop already, and a
 * button cannot contain one.
 */
export function Tooltip({ text, children }: { text: string; children: ReactNode }) {
  const id = useId();
  return (
    <span className="Tooltip">
      <button type="button" className="Tooltip__anchor" aria-describedby={id}>
        {children}
      </button>
      <span className="Tooltip__bubble" role="tooltip" id={id}>
        {text}
      </span>
    </span>
  );
}
