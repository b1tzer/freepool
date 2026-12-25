// One breadcrumb for every file surface: Files and Trash (device
// files have no folders, so they don't use it).
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
import type { BreadcrumbItem as Crumb } from "@/lib/types";

export function FileBreadcrumbs({
  items,
  onNavigate,
}: {
  items: Crumb[];
  onNavigate: (id: string) => void;
}) {
  return (
    <Breadcrumb>
      <BreadcrumbList>
        {items.map((c, i) =>
          i === items.length - 1 ? (
            <BreadcrumbItem key={c.id || "root"}>
              <BreadcrumbPage>{c.name}</BreadcrumbPage>
            </BreadcrumbItem>
          ) : (
            <span key={c.id || "root"} className="inline-flex items-center gap-1.5">
              <BreadcrumbItem>
                <BreadcrumbLink
                  href="#"
                  onClick={(e) => {
                    e.preventDefault();
                    onNavigate(c.id);
                  }}
                >
                  {c.name}
                </BreadcrumbLink>
              </BreadcrumbItem>
              <BreadcrumbSeparator />
            </span>
          ),
        )}
      </BreadcrumbList>
    </Breadcrumb>
  );
}
