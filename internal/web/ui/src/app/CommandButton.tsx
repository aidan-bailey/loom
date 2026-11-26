import type { ReactElement } from "react";

import { Button } from "@/components/ui/button";

import {
  commandById,
  commandEnabled,
  runCommand,
  useCommandBusy,
  useCommandContext,
} from "./commands";

// CommandButton draws a registered command as a button: its title (or
// `label`), its icon, off when the command is not enabled and while the
// command is in flight for the route's session (runCommand's in-flight set, so
// every button of the command and key goes off together and a double tap runs
// it once). `disabled` is the caller's own form state (an empty reply, an
// unanswered question), joined to the command's enablement and never a
// replacement for it. `onRan` is called once the command ran and did not refuse (a declined
// sheet, a refusal or a failure does not call it). Confirmation and toasts are runCommand's, so every
// command behaves alike.
export function CommandButton({
  id,
  args,
  disabled,
  variant,
  size,
  label,
  onRan,
}: {
  id: string;
  args?: unknown;
  disabled?: boolean;
  variant?: "default" | "secondary" | "ghost" | "outline" | "destructive";
  size?: "default" | "sm" | "lg" | "icon";
  label?: string;
  onRan?: () => void;
}): ReactElement {
  const ctx = useCommandContext();
  const command = commandById(id);
  if (command === undefined) throw new Error(`loom: unknown command ${id}`);
  const busy = useCommandBusy(command, ctx, args);

  const title = typeof command.title === "function" ? command.title(ctx) : command.title;
  const Icon = command.icon;

  const run = (): void => {
    void runCommand(command, ctx, args).then((ran) => {
      if (ran) onRan?.();
    });
  };

  return (
    <Button
      variant={variant}
      size={size}
      disabled={busy || disabled === true || !commandEnabled(command, ctx)}
      aria-label={size === "icon" ? title : undefined}
      onClick={run}
    >
      {Icon === undefined ? null : <Icon aria-hidden="true" />}
      {size === "icon" ? null : (label ?? title)}
    </Button>
  );
}
