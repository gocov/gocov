import type { ReactNode } from "react";
import "./CodeBlock.css";

/**
 * A copyable block — a CI snippet, a command. It scrolls sideways rather than
 * wrapping, and takes focus so a keyboard can scroll it.
 */
export function CodeBlock({ children, label }: { children: ReactNode; label?: string }) {
  return (
    // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- a block that scrolls sideways needs focus to be scrolled by keyboard
    <pre className="CodeBlock" tabIndex={0} role="group" aria-label={label ?? "Code"}>
      <code>{children}</code>
    </pre>
  );
}
