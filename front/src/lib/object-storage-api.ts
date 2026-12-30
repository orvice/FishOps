// Client for the admin-only ObjectStorageService: browsing Wasabi buckets. Nothing
// here can change an object.
import { createClient } from "@connectrpc/connect"
import { timestampDate, timestampFromDate } from "@bufbuild/protobuf/wkt"
import type { Timestamp } from "@bufbuild/protobuf/wkt"

import { call, transport } from "@/lib/api"
import {
  ObjectStorageService,
  StorageObjectDisposition,
  StorageObjectPreviewKind,
  type ObjectStorageBucket as PbBucket,
  type StorageObject as PbObject,
} from "@/gen/neoline/v1/object_storage_pb"

const client = createClient(ObjectStorageService, transport)

export interface ObjectStorageBucket {
  id: string
  name: string
  region: string
  bucket: string
  /** Empty, or a key prefix ending in "/". */
  root_prefix: string
  access_key_id: string
  credentials_verified_at?: string
  /** Also the version: the server refuses an update based on an older one. */
  updated_at?: string
}

export interface ObjectStorageBucketInput {
  name: string
  region: string
  bucket: string
  root_prefix: string
  access_key_id: string
  /** Empty keeps the stored secret on update. */
  secret_access_key: string
}

export interface StorageObject {
  key: string
  size: number
  last_modified?: string
  etag: string
}

export interface StorageListing {
  folders: string[]
  objects: StorageObject[]
  next_page_token: string
}

export interface StorageObjectDetails {
  object: StorageObject
  content_type: string
  content_encoding: string
  cache_control: string
  metadata: Record<string, string>
  preview: "text" | "image" | "none"
}

export interface StorageTextPreview {
  text: string
  truncated: boolean
  binary: boolean
}

// Service URLs published by Wasabi. The server accepts any well-formed region, so a
// region missing here only needs an entry in this list.
export const wasabiRegions: { id: string; label: string }[] = [
  { id: "us-east-1", label: "弗吉尼亚" },
  { id: "us-east-2", label: "弗吉尼亚 2" },
  { id: "us-central-1", label: "得克萨斯" },
  { id: "us-west-1", label: "俄勒冈" },
  { id: "us-west-2", label: "圣何塞" },
  { id: "ca-central-1", label: "多伦多" },
  { id: "eu-central-1", label: "阿姆斯特丹" },
  { id: "eu-central-2", label: "法兰克福" },
  { id: "eu-west-1", label: "英国" },
  { id: "eu-west-2", label: "巴黎" },
  { id: "eu-west-3", label: "英国 2" },
  { id: "eu-south-1", label: "米兰" },
  { id: "ap-northeast-1", label: "东京" },
  { id: "ap-northeast-2", label: "大阪" },
  { id: "ap-southeast-1", label: "新加坡" },
  { id: "ap-southeast-2", label: "悉尼" },
]

export const objectStorageKeys = {
  all: ["object-storage"] as const,
  buckets: ["object-storage", "buckets"] as const,
  listing: (bucketId: string, prefix: string) =>
    ["object-storage", "listing", bucketId, prefix] as const,
  object: (bucketId: string, key: string) =>
    ["object-storage", "object", bucketId, key] as const,
  text: (bucketId: string, key: string) =>
    ["object-storage", "text", bucketId, key] as const,
  image: (bucketId: string, key: string) =>
    ["object-storage", "image", bucketId, key] as const,
}

function iso(ts?: Timestamp): string | undefined {
  return ts ? timestampDate(ts).toISOString() : undefined
}

function bucketFromProto(b: PbBucket): ObjectStorageBucket {
  return {
    id: b.id,
    name: b.name,
    region: b.region,
    bucket: b.bucket,
    root_prefix: b.rootPrefix,
    access_key_id: b.accessKeyId,
    credentials_verified_at: iso(b.credentialsVerifiedAt),
    updated_at: iso(b.updatedAt),
  }
}

function bucketInit(input: ObjectStorageBucketInput) {
  return {
    name: input.name,
    region: input.region,
    bucket: input.bucket,
    rootPrefix: input.root_prefix,
    accessKeyId: input.access_key_id,
  }
}

function objectFromProto(o: PbObject): StorageObject {
  return {
    key: o.key,
    size: Number(o.size),
    last_modified: iso(o.lastModified),
    etag: o.etag,
  }
}

function previewFromProto(
  kind: StorageObjectPreviewKind
): StorageObjectDetails["preview"] {
  switch (kind) {
    case StorageObjectPreviewKind.TEXT:
      return "text"
    case StorageObjectPreviewKind.IMAGE:
      return "image"
    default:
      return "none"
  }
}

export const objectStorageApi = {
  listBuckets: () =>
    call<ObjectStorageBucket[]>(async () => {
      const res = await client.listObjectStorageBuckets({ pageSize: 200 })
      return res.buckets.map(bucketFromProto)
    }),

  createBucket: (input: ObjectStorageBucketInput) =>
    call<void>(async () => {
      await client.createObjectStorageBucket({
        bucket: bucketInit(input),
        secretAccessKey: input.secret_access_key,
      })
    }),

  updateBucket: (
    current: ObjectStorageBucket,
    input: ObjectStorageBucketInput
  ) =>
    call<void>(async () => {
      await client.updateObjectStorageBucket({
        objectStorageBucketId: current.id,
        bucket: {
          ...bucketInit(input),
          updatedAt: current.updated_at
            ? timestampFromDate(new Date(current.updated_at))
            : undefined,
        },
        secretAccessKey: input.secret_access_key,
      })
    }),

  deleteBucket: (id: string) =>
    call<void>(async () => {
      await client.deleteObjectStorageBucket({ objectStorageBucketId: id })
    }),

  listObjects: (bucketId: string, prefix: string, pageToken: string) =>
    call<StorageListing>(async () => {
      const res = await client.listStorageObjects({
        objectStorageBucketId: bucketId,
        prefix,
        pageToken,
      })
      return {
        folders: res.folders,
        objects: res.objects.map(objectFromProto),
        next_page_token: res.nextPageToken,
      }
    }),

  getObject: (bucketId: string, key: string) =>
    call<StorageObjectDetails>(async () => {
      const res = await client.getStorageObject({
        objectStorageBucketId: bucketId,
        key,
      })
      return {
        object: objectFromProto(res.object!),
        content_type: res.contentType,
        content_encoding: res.contentEncoding,
        cache_control: res.cacheControl,
        metadata: res.metadata,
        preview: previewFromProto(res.previewKind),
      }
    }),

  previewText: (bucketId: string, key: string) =>
    call<StorageTextPreview>(async () => {
      const res = await client.previewStorageObject({
        objectStorageBucketId: bucketId,
        key,
      })
      return { text: res.text, truncated: res.truncated, binary: res.binary }
    }),

  // The returned URL grants access to the object for five minutes, so callers use it
  // at once and never put it in the address bar or in storage.
  presign: (bucketId: string, key: string, use: "download" | "image") =>
    call<string>(async () => {
      const res = await client.presignStorageObject({
        objectStorageBucketId: bucketId,
        key,
        disposition:
          use === "download"
            ? StorageObjectDisposition.ATTACHMENT
            : StorageObjectDisposition.INLINE,
      })
      return res.url
    }),
}
