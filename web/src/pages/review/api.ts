// The reads and the writes of the review desk.
import { useEffect } from 'preact/hooks'
import { get, send } from '../../api/client'
import { type Resource, useResource } from '../../api/resource'
import type {
  CommentDraft,
  FileDiff,
  MergeRequest,
  MergeResult,
  ReviewComment,
  ReviewDetail,
  ReviewFile,
  ReviewLinks,
  ReviewRound,
  ReviewsPage,
  SubmitReview,
  ViewedMark,
} from '../../api/wire/review'

export const reviewPath = (key: string, tail = ''): `/v1/${string}` =>
  `/v1/reviews/${encodeURIComponent(key)}${tail}`

// Also reads again on focus and each minute: a member sends no signal to this daemon for each change.
function useLive<T>(r: Resource<T>): Resource<T> {
  useEffect(() => {
    const again = () => void r.reload()
    const timer = setInterval(again, 60_000)
    addEventListener('focus', again)
    return () => {
      clearInterval(timer)
      removeEventListener('focus', again)
    }
  }, [r])
  return r
}

// The reviews of all machines. With merged, also the merged ones.
export function useReviews(merged: boolean): Resource<ReviewsPage> {
  return useLive(
    useResource(
      `reviews:${merged}`,
      (signal) =>
        get<ReviewsPage>('/v1/reviews', { query: { all: 1, merged: merged ? 1 : undefined }, signal }),
      ['state/reviews', 'state/group'],
    ),
  )
}

export type Place = { key: string; kind: 'code' | 'plan'; machine: string | undefined; fold: boolean }

export function useDetail({ key, kind, machine, fold }: Place): Resource<ReviewDetail> {
  return useLive(
    useResource(
      `review:${kind}:${machine ?? ''}:${fold}:${key}`,
      (signal) =>
        get<ReviewDetail>(reviewPath(key), { query: { kind, machine, fold: fold ? 1 : undefined }, signal }),
      ['state/reviews', 'state/group'],
    ),
  )
}

// key is the review that holds the file.
export function useDiff(
  key: string,
  machine: string | undefined,
  file: ReviewFile,
  full: boolean,
): Resource<FileDiff> {
  const { repo, path } = file
  return useLive(
    useResource(
      `diff:${machine ?? ''}:${key}:${repo}:${full}:${path}`,
      (signal) =>
        get<FileDiff>(reviewPath(key, '/diff'), {
          query: { repo, path, context: full ? 'full' : undefined, machine },
          signal,
        }),
      ['state/reviews'],
    ),
  )
}

export function useLinks(key: string, machine: string | undefined): Resource<ReviewLinks> {
  return useLive(
    useResource(
      `links:${machine ?? ''}:${key}`,
      (signal) => get<ReviewLinks>(reviewPath(key, '/links'), { query: { machine }, signal }),
      ['state/reviews', 'state/group'],
    ),
  )
}

const kindOf = (note: ReviewComment) => ('block' in note.anchor ? 'plan' : 'code')

// The writes to the reviews of one machine. Each one reads the desk again, also after a failure.
export class ReviewClient {
  constructor(
    private readonly machine: string | undefined,
    private readonly reload: () => unknown,
  ) {}

  viewed(key: string, mark: ViewedMark): Promise<void> {
    return this.write('PUT', key, '/viewed', mark)
  }

  addNote(key: string, draft: CommentDraft): Promise<ReviewComment> {
    return this.write('POST', key, '/comments', draft)
  }

  editNote(note: ReviewComment, text: string): Promise<ReviewComment> {
    return this.write('PATCH', note.key, `/comments/${note.id}`, { text }, kindOf(note))
  }

  deleteNote(note: ReviewComment): Promise<void> {
    return this.write('DELETE', note.key, `/comments/${note.id}`, undefined, kindOf(note))
  }

  submit(key: string, body: SubmitReview): Promise<ReviewRound> {
    return this.write('POST', key, '/submit', body)
  }

  unapprove(key: string): Promise<void> {
    return this.write('DELETE', key, '/approval')
  }

  merge(key: string, body: MergeRequest): Promise<MergeResult> {
    return this.write('POST', key, '/merge', body)
  }

  fix(key: string): Promise<ReviewRound> {
    return this.write('POST', key, '/fix')
  }

  private async write<T>(
    method: 'POST' | 'PUT' | 'PATCH' | 'DELETE',
    key: string,
    tail: string,
    body?: unknown,
    kind?: 'code' | 'plan',
  ): Promise<T> {
    try {
      return await send<T>(method, reviewPath(key, tail), body, { query: { machine: this.machine, kind } })
    } finally {
      this.reload()
    }
  }
}
