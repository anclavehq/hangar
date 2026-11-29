export type Target = "hangar" | "rustfs" | "minio";

export const targets: readonly Target[] = ["hangar", "rustfs", "minio"];

export const targetLabels: Record<Target, string> = {
	hangar: "Hangar",
	rustfs: "RustFS 1.0.7",
	minio: "MinIO 2025-10-15",
};

export interface Throughput {
	value: number;
	p50: number;
	p99: number;
}

export interface Workload {
	name: string;
	unit: "MiB/s" | "ops/s";
	concurrency: number;
	results: Record<Target, Throughput>;
}

export interface FootprintRow {
	name: string;
	unit: string;
	values: Record<Target, number>;
}

export const run = {
	date: "2026-11-29",
	hangarVersion: "main at 44c8363",
	host: "Apple M4, 24 GB, Colima VM (6 vCPU, 8 GiB), Docker 29.5",
	limits: "each server capped at 2 CPUs and 2 GiB of memory",
	client: "MinIO warp 1.8.2 on the host, 3 rounds of 5 s per workload, median reported",
	command: "tools/bench/run.sh",
} as const;

export const workloads: readonly Workload[] = [
	{
		name: "PUT 4 KiB",
		unit: "MiB/s",
		concurrency: 32,
		results: {
			hangar: { value: 41.7, p50: 2.6, p99: 8.1 },
			rustfs: { value: 15.2, p50: 8.0, p99: 14.2 },
			minio: { value: 18.9, p50: 5.9, p99: 31.7 },
		},
	},
	{
		name: "GET 4 KiB",
		unit: "MiB/s",
		concurrency: 32,
		results: {
			hangar: { value: 74.4, p50: 1.6, p99: 4.3 },
			rustfs: { value: 74.5, p50: 1.6, p99: 3.9 },
			minio: { value: 40.5, p50: 1.9, p99: 42.3 },
		},
	},
	{
		name: "PUT 1 MiB",
		unit: "MiB/s",
		concurrency: 16,
		results: {
			hangar: { value: 199.6, p50: 76.5, p99: 135.5 },
			rustfs: { value: 184.4, p50: 82.8, p99: 134.9 },
			minio: { value: 197.6, p50: 82.2, p99: 137.9 },
		},
	},
	{
		name: "GET 1 MiB",
		unit: "MiB/s",
		concurrency: 16,
		results: {
			hangar: { value: 346.5, p50: 42.0, p99: 76.1 },
			rustfs: { value: 327.8, p50: 47.8, p99: 72.8 },
			minio: { value: 319.1, p50: 46.4, p99: 78.5 },
		},
	},
	{
		name: "PUT 64 MiB",
		unit: "MiB/s",
		concurrency: 4,
		results: {
			hangar: { value: 225.6, p50: 1164.6, p99: 1291.7 },
			rustfs: { value: 186.9, p50: 1401.7, p99: 1440.6 },
			minio: { value: 193.4, p50: 1356.7, p99: 1427.4 },
		},
	},
	{
		name: "GET 64 MiB",
		unit: "MiB/s",
		concurrency: 4,
		results: {
			hangar: { value: 309.8, p50: 850.5, p99: 870.8 },
			rustfs: { value: 310.7, p50: 830.6, p99: 933.2 },
			minio: { value: 302.4, p50: 842.6, p99: 936.1 },
		},
	},
	{
		name: "LIST 10,000 keys",
		unit: "ops/s",
		concurrency: 8,
		results: {
			hangar: { value: 363761, p50: 25.1, p99: 49.2 },
			rustfs: { value: 82541, p50: 111.3, p99: 198.3 },
			minio: { value: 83783, p50: 95.0, p99: 370.6 },
		},
	},
];

export const footprint: readonly FootprintRow[] = [
	{ name: "Disk used for 1 GiB with 75% duplicates", unit: "MiB", values: { hangar: 257, rustfs: 1028, minio: 1026 } },
	{ name: "Idle memory (RSS)", unit: "MiB", values: { hangar: 4, rustfs: 17, minio: 65 } },
	{ name: "Peak memory, PUT 1 MiB", unit: "MiB", values: { hangar: 97, rustfs: 210, minio: 470 } },
	{ name: "Peak memory, GET 1 MiB", unit: "MiB", values: { hangar: 110, rustfs: 229, minio: 602 } },
	{ name: "Peak memory, PUT 64 MiB", unit: "MiB", values: { hangar: 157, rustfs: 223, minio: 722 } },
	{ name: "Peak memory, GET 64 MiB", unit: "MiB", values: { hangar: 364, rustfs: 524, minio: 810 } },
	{ name: "Container image", unit: "MB", values: { hangar: 8.7, rustfs: 132.7, minio: 40.9 } },
	{ name: "Startup to first response", unit: "s", values: { hangar: 0.03, rustfs: 0.03, minio: 0.29 } },
];

export interface Highlight {
	label: string;
	headline: string;
	caption: string;
	unit: string;
	lowerIsBetter: boolean;
	values: Record<Target, number>;
}

export const highlights: readonly Highlight[] = [
	{
		label: "Disk used · 1 GiB uploaded, 256 MiB unique",
		headline: "4×",
		caption: "less disk than RustFS and MinIO",
		unit: "MiB",
		lowerIsBetter: true,
		values: { hangar: 257, rustfs: 1028, minio: 1026 },
	},
	{
		label: "Peak memory · GET 1 MiB, 16 clients",
		headline: "2×",
		caption: "less memory than RustFS, 5.5× less than MinIO",
		unit: "MiB",
		lowerIsBetter: true,
		values: { hangar: 110, rustfs: 229, minio: 602 },
	},
	{
		label: "PUT throughput · 4 KiB objects, 32 clients",
		headline: "2.2×",
		caption: "MinIO, 2.7× RustFS",
		unit: "MiB/s",
		lowerIsBetter: false,
		values: { hangar: 41.7, rustfs: 15.2, minio: 18.9 },
	},
];
