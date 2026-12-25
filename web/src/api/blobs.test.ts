import { describe, expect, it } from 'vitest'
import { homeFile } from './blobs'

describe('homeFile', () => {
  it.each([
    ['http://100.64.0.1:7690/v1/item-files/a%20b?key=ABC-1', '/v1/item-files/a%20b?key=ABC-1'],
    ['/v1/item-files/x?key=ABC-1', '/v1/item-files/x?key=ABC-1'],
    ['https://plane.example/uploads/x.pdf?signature=1', undefined],
  ])('reads %s', (url, path) => {
    expect(homeFile(url)).toBe(path)
  })
})
