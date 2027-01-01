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

#include <fcntl.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/statfs.h>
#include <sys/wait.h>
#include <unistd.h>

#include <cstdio>
#include <cstdlib>
#include <cstring>

// The first worker creates anonymous memory. Each successor starts with the
// same address mapped by the Sentry before the worker's first instruction.
int main(int argc, char** argv) {
  constexpr int kPage = 4096;
  auto* mem = reinterpret_cast<char*>(0x40000000);
  if (argc != 2 || getenv("HIVE_TEST_DSN") != nullptr ||
      access("/socket", F_OK) == 0 || access("/tmp", X_OK) == 0) {
    return 1;
  }
  const char branch = argv[1][0];
  FILE* mounts = fopen("/proc/self/mountinfo", "r");
  if (mounts == nullptr) {
    return 14;
  }
  char line[1024];
  bool mounted = false;
  while (fgets(line, sizeof(line), mounts) != nullptr) {
    if (strstr(line, " /work ") && strstr(line, " - csf ")) {
      mounted = true;
    }
  }
  if (fclose(mounts) != 0 || !mounted) {
    return 15;
  }
  struct statfs fs;
  if (statfs("/work", &fs) != 0 || fs.f_type != 0x43534631) {
    return 18;
  }
  struct stat tool;
  unsigned char bytes[2];
  int link = open("/work/tool", O_RDONLY);
  if (link < 0 || lstat("/work/tool", &tool) != 0 || !S_ISLNK(tool.st_mode) ||
      fstat(link, &tool) != 0 || !S_ISREG(tool.st_mode) ||
      (tool.st_mode & 0777) != 0700 || read(link, bytes, 2) != 2 ||
      bytes[0] != 0 || bytes[1] != 0xff || close(link) != 0) {
    return 19;
  }
  int fd = open("/work/data", O_RDWR);
  if (fd != 3) {
    return 10;
  }
  if (branch == 'p') {
    if (mmap(mem, 2 * kPage, PROT_READ | PROT_WRITE,
             MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED_NOREPLACE, -1, 0) != mem) {
      return 2;
    }
    memset(mem, 'p', kPage);
    memset(mem + kPage, 'z', kPage);
    if (write(fd, mem, kPage) != kPage) {
      return 3;
    }
  }

  char file[kPage];
  if (branch == 's' && (pread(fd, file, kPage, 0) != kPage || file[1] != 'p')) {
    return 16;
  }
  if (branch == 'c' && (static_cast<volatile char*>(mem)[kPage] != 'z' ||
                        madvise(mem + kPage, kPage, MADV_DONTNEED) != 0)) {
    return 17;
  }
  char signal;
  if (write(1, "R", 1) != 1 || read(0, &signal, 1) != 1) {
    return 4;
  }
  if (branch == 'x') {
    // The requested page does not exist in the pinned commit.
    return static_cast<volatile char*>(mem)[2 * kPage];
  }
  if (pread(fd, file, kPage, 0) != kPage) {
    return 5;
  }
  for (int i = 0; i < kPage; ++i) {
    const char expected = branch == 's' && i == 1 ? '!' : 'p';
    if (mem[kPage + i] != 'z' || mem[i] != 'p' || file[i] != expected) {
      return 6;
    }
  }
  if (branch != 'p') {
    const pid_t pid = fork();
    if (pid == 0) {
      static_cast<volatile char*>(mem)[0] = 'c';
      _exit(0);
    }
    int status;
    if (pid < 0 || waitpid(pid, &status, 0) != pid || status != 0 ||
        static_cast<volatile char*>(mem)[0] != 'p') {
      return 7;
    }
    mem[0] = branch;
    if (pwrite(fd, &branch, 1, kPage - 1) != 1) {
      return 8;
    }
  }
  if (branch == 'l') {
    struct stat st;
    if (ftruncate(fd, kPage + 1) == 0 || fstat(fd, &st) != 0 ||
        st.st_size != kPage || ftruncate(fd, kPage - 1) != 0 ||
        lseek(fd, 0, SEEK_END) != kPage - 1 || write(fd, &branch, 1) != 1) {
      return 11;
    }
  }
  if (branch == 's' &&
      (rename("/work/data", "/work/real") == 0 ||
       symlink("data", "/work/link") == 0 || unlink("/work/tool") == 0 ||
       open("/work/other", O_WRONLY | O_CREAT, 0600) >= 0)) {
    return 13;
  }
  if (write(1, "W", 1) != 1 || read(0, &signal, 1) != 1) {
    return 9;
  }
  return close(fd) == 0 ? 0 : 12;
}
