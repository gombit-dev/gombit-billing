import { useCallback, useEffect, useState } from "react";
import { useForm } from "react-hook-form";
import { Link } from "react-router";

import { useApiClient } from "../api/client";
import { applyContractErrors } from "../api/formErrors";
import { ContractError, unwrap } from "../api/generated/client";
import type { components } from "../api/generated/schema";

type Project = components["schemas"]["ProjectData"];

/** The signed-in user's projects. The server enforces the plan; this page only explains it. */
export function ProjectsPage() {
  const client = useApiClient();
  const [projects, setProjects] = useState<Project[]>([]);
  const [total, setTotal] = useState(0);
  const [error, setError] = useState<unknown>();
  const form = useForm<{ name: string }>({ defaultValues: { name: "" } });

  const load = useCallback(async () => {
    const page = await unwrap(await client.GET("/api/v1/projects", { params: { query: { per_page: 100 } } }));
    setProjects(page?.data ?? []);
    setTotal(page?.meta?.total ?? 0);
  }, [client]);

  useEffect(() => {
    load().catch(setError);
  }, [load]);

  async function run(action: () => Promise<void>) {
    setError(undefined);
    try {
      await action();
    } catch (err: unknown) {
      if (!applyContractErrors(form.setError, err)) {
        setError(err);
      }
    }
  }

  const create = form.handleSubmit((values) =>
    run(async () => {
      await unwrap(await client.POST("/api/v1/projects", { body: values }));
      form.reset();
      await load();
    }),
  );

  const remove = (project: Project) =>
    run(async () => {
      await unwrap(await client.DELETE("/api/v1/projects/{id}", { params: { path: { id: String(project.id) } } }));
      await load();
    });

  const download = () =>
    run(async () => {
      const file = await unwrap(await client.GET("/api/v1/projects/export", { parseAs: "blob" }));
      if (!(file instanceof Blob)) {
        return;
      }
      const link = document.createElement("a");
      link.href = URL.createObjectURL(file);
      link.download = "projects.csv";
      link.click();
      URL.revokeObjectURL(link.href);
    });

  return (
    <section>
      <h1>Projects</h1>
      <form onSubmit={(event) => void create(event)}>
        <label>
          Name <input type="text" maxLength={120} {...form.register("name", { required: "Name is required" })} />
        </label>{" "}
        <button type="submit" disabled={form.formState.isSubmitting}>
          Create
        </button>
        {form.formState.errors.name?.message ? <p role="alert">{form.formState.errors.name.message}</p> : null}
      </form>
      {error !== undefined ? <Problem error={error} /> : null}
      <p>{total} in total</p>
      <ul>
        {projects.map((project) => (
          <li key={project.id}>
            {project.name}{" "}
            <button type="button" aria-label={`Delete ${project.name}`} onClick={() => void remove(project)}>
              Delete
            </button>
          </li>
        ))}
      </ul>
      <button type="button" onClick={() => void download()}>
        Export as CSV
      </button>
    </section>
  );
}

function Problem({ error }: { error: unknown }) {
  return (
    <p role="alert">
      {error instanceof Error ? error.message : "The request failed."}{" "}
      {error instanceof ContractError && error.code === "plan_required" ? <Link to="/billing">See the plans</Link> : null}
    </p>
  );
}
