// Copyright 2027 The gVisor Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

#define _POSIX_C_SOURCE 200809L
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

// This is the entire function under test.
__attribute__((noinline)) void copy_bytes(void* dst, const void* src,
                                          size_t bytes) {
  memcpy(dst, src, bytes);
}

static uint64_t now(void) {
  struct timespec ts;
  if (clock_gettime(CLOCK_MONOTONIC, &ts)) abort();
  return (uint64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}

// Each page has a distinct pattern and every round changes every page.
static void fill(uint64_t* p, size_t bytes, uint64_t round) {
  uint64_t stamp = (round & 1) ? ~round : round;
  for (size_t i = 0; i < bytes / 8; ++i)
    p[i] = (i / 512 * UINT64_C(0x0101010101010101)) ^ stamp;
}

int main(int argc, char** argv) {
  size_t pages = argc > 1 ? strtoul(argv[1], NULL, 10) : 256;
  unsigned round = argc > 2 ? strtoul(argv[2], NULL, 10) : 1;
  int hive = argc == 4 && !strcmp(argv[3], "hive");
  if (!pages || pages > 256 || !round || round > 255) return 1;
  size_t bytes = pages * 4096;
  unsigned char* src = malloc(bytes);
  unsigned char* dst = hive ? (void*)0x40000000 : malloc(bytes);
  if (!src || !dst) return 2;
  fill((uint64_t*)src, bytes, round - 1);
  if (!hive) fill((uint64_t*)dst, bytes, round - 1);
  uint64_t start = now();
  if (memcmp(dst, src, bytes)) return 3;
  uint64_t first = now() - start;
  unsigned before = dst[0];
  fill((uint64_t*)src, bytes, round);

  start = now();
  copy_bytes(dst, src, bytes);
  uint64_t copy = now() - start;

  uint64_t durable = 0;
  if (hive) {
    char ack;
    if (write(1, "W", 1) != 1 || read(0, &ack, 1) != 1 || ack != 'C') return 4;
    durable = now() - start;
  }
  if (memcmp(dst, src, bytes)) return 5;
  // Diagnostics after all primary timers: empty bracket, then a repeat copy.
  start = now();
  uint64_t clock_ns = now() - start;
  start = now();
  copy_bytes(dst, src, bytes);
  uint64_t again = now() - start;
  if (memcmp(dst, src, bytes)) return 6;
  if (hive) {
    uint64_t sample[] = {first, copy, durable, before, dst[0], clock_ns, again};
    if (write(1, sample, sizeof(sample)) != sizeof(sample)) return 7;
  } else {
    printf("bytes=%zu copy_ns=%" PRIu64 " clock_ns=%" PRIu64
           " repeat_ns=%" PRIu64 " before=%02x after=%02x\n",
           bytes, copy, clock_ns, again, before, dst[0]);
  }
  return 0;
}
