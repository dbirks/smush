import { Component, createElement } from "react";
import type { ReactNode } from "react";
import { log } from "@smush/runtime";
import { EmptyState } from "./components.js";

export interface ErrorBoundaryProps {
  children?: ReactNode;
}

interface ErrorBoundaryState {
  error: Error | null;
}

export function formatErrorMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  if (typeof err === "string") return err;
  try {
    return JSON.stringify(err) ?? String(err);
  } catch {
    return String(err);
  }
}

export function safeLogError(err: unknown): void {
  const message = formatErrorMessage(err);
  try {
    log("error", message);
  } catch {
    // Host bridge may not be installed in isolated unit tests.
  }
}

/**
 * Top-level boundary wrapping every mounted React app so render/lifecycle errors render an
 * EmptyState diagnostic and log via runtime.log("error") instead of crashing the host.
 */
export class SmushErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  override state: ErrorBoundaryState = { error: null };

  static getDerivedStateFromError(error: unknown): ErrorBoundaryState {
    return {
      error: error instanceof Error ? error : new Error(formatErrorMessage(error)),
    };
  }

  override componentDidCatch(error: unknown): void {
    safeLogError(error);
  }

  override render(): ReactNode {
    if (this.state.error !== null) {
      return createElement(EmptyState, {
        title: "Something went wrong",
        message: this.state.error.message,
      });
    }
    return this.props.children ?? null;
  }
}
