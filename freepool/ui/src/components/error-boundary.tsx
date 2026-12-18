import { Component, type ReactNode } from "react";

import { Button } from "@/components/ui/button";

/**
 * Catches render errors anywhere below it and shows a readable message
 * instead of a blank page. Without this, one throwing component
 * unmounts the whole React tree and the user sees nothing at all
 * (that is how the v0.7.0 SheetTrigger bug presented).
 */
export class ErrorBoundary extends Component<
  { children: ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null };

  static getDerivedStateFromError(error: Error) {
    return { error };
  }

  componentDidCatch(error: Error, info: { componentStack?: string }) {
    console.error("界面渲染出错：", error, info.componentStack);
  }

  render() {
    if (this.state.error) {
      return (
        <div className="flex min-h-screen items-center justify-center px-4">
          <div className="w-full max-w-md rounded-lg border bg-card p-6 text-card-foreground shadow-sm">
            <h1 className="text-base font-semibold">界面渲染出错了</h1>
            <p className="mt-2 text-sm text-muted-foreground">
              页面加载时遇到了问题，文件和设置都没有被改动。
            </p>
            <p className="mt-3 break-all rounded-md bg-muted px-3 py-2 font-mono text-xs">
              {this.state.error.message}
            </p>
            <div className="mt-4 flex gap-2">
              <Button onClick={() => window.location.reload()}>重新加载</Button>
              <Button
                variant="outline"
                onClick={() => this.setState({ error: null })}
              >
                再试一次
              </Button>
            </div>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}
