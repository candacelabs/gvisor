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
#include <sys/mount.h>
#include <sys/stat.h>
#include <sys/statfs.h>
#include <sys/statvfs.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

#include <cerrno>
#include <cstdio>
#include <cstdlib>
#include <cstring>

static bool SameTime(const timespec& a, const timespec& b) {
  return a.tv_sec == b.tv_sec && a.tv_nsec == b.tv_nsec;
}

static bool TimesChanged(const struct stat& before, const struct stat& after) {
  return !SameTime(before.st_mtim, after.st_mtim) &&
         !SameTime(before.st_ctim, after.st_ctim);
}

// A large request transfers one 64 KiB block. The next call resumes at
// the returned count; positioned I/O does not move the offset.
static bool CheckTransfers(int fd) {
  constexpr int kBlock = 64 * 1024;
  char src[kBlock + 1], dst[kBlock + 1];
  memset(src, 't', sizeof(src));
  struct stat before, after;
  if (fstat(fd, &before) || write(fd, src, sizeof(src)) != kBlock ||
      lseek(fd, 0, SEEK_CUR) != kBlock || fstat(fd, &after) ||
      !TimesChanged(before, after)) {
    return false;
  }
  before = after;
  return pwrite(fd, "!", 1, kBlock) == 1 && fstat(fd, &after) == 0 &&
         TimesChanged(before, after) && lseek(fd, 0, SEEK_CUR) == kBlock &&
         lseek(fd, 0, SEEK_SET) == 0 && read(fd, dst, sizeof(dst)) == kBlock &&
         memcmp(src, dst, kBlock) == 0 && pread(fd, dst, 1, 0) == 1 &&
         dst[0] == 't' && read(fd, dst, 1) == 1 && dst[0] == '!';
}

// The first worker creates anonymous memory. Each successor starts with the
// same address mapped by the Sentry before the worker's first instruction.
int main(int argc, char** argv) {
  constexpr int kPage = 4096;
  auto* mem = reinterpret_cast<char*>(0x40000000);
  const bool script = argc == 3 && strcmp(argv[0], "/worker") == 0 &&
                      strcmp(argv[1], "/work/script") == 0 &&
                      strcmp(argv[2], "a") == 0;
  const bool binary = argc == 2 && strcmp(argv[1], "a") != 0;
  if ((!script && !binary) || getenv("HIVE_TEST_DSN") != nullptr ||
      access("/socket", F_OK) == 0 || access("/tmp", X_OK) == 0) {
    return 1;
  }
  const char branch = argv[argc - 1][0];
  if (script) {
    constexpr char expected[] = "#!/worker\nrestored\n";
    char contents[sizeof(expected)];
    int fd = open(argv[1], O_RDONLY);
    if (fd < 0 ||
        read(fd, contents, sizeof(contents)) != sizeof(expected) - 1 ||
        memcmp(contents, expected, sizeof(expected) - 1) != 0 ||
        close(fd) != 0) {
      return 24;
    }
  }
  char cwd[sizeof("/work")];
  if (getcwd(cwd, sizeof(cwd)) == nullptr || strcmp(cwd, "/work") != 0 ||
      open("underlying-marker", O_RDONLY) != -1 || errno != ENOENT) {
    return 20;
  }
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
  if (statfs(".", &fs) != 0 || fs.f_type != 0x43534631) {
    return 18;
  }
  if (branch == 's') {
    // This worker has CAP_SYS_ADMIN. A remount can retain the workspace
    // restrictions but cannot clear any of them, including inherited noexec.
    constexpr unsigned long initial = ST_NOSUID | ST_NODEV | ST_NOEXEC;
    if ((fs.f_flags & initial) != initial) {
      return 27;
    }
    constexpr unsigned long flags =
        MS_REMOUNT | MS_NOSUID | MS_NODEV | MS_NOEXEC;
    if (mount(nullptr, "/work", nullptr, flags, nullptr) != 0) {
      return 25;
    }
    constexpr unsigned long restrictions[] = {MS_NOSUID, MS_NODEV, MS_NOEXEC};
    for (auto flag : restrictions) {
      if (mount(nullptr, "/work", nullptr, flags & ~flag, nullptr) != -1 ||
          errno != EPERM) {
        return 26;
      }
    }
  }
  struct stat tool;
  unsigned char bytes[2];
  int link = open("tool", O_RDONLY);
  if (link < 0 || lstat("tool", &tool) != 0 || !S_ISLNK(tool.st_mode) ||
      fstat(link, &tool) != 0 || !S_ISREG(tool.st_mode) ||
      (tool.st_mode & 0777) != 0700 || read(link, bytes, 2) != 2 ||
      bytes[0] != 0 || bytes[1] != 0xff || close(link) != 0) {
    return 19;
  }
  if (branch == 's') {
    int large = open("bin/tool", O_RDWR);
    if (large < 0 || !CheckTransfers(large) || close(large) != 0) {
      return 28;
    }
  }
  int fd = open("data", O_RDWR);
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
  // Worker a leaves the second page unfaulted until the supervisor captures it.
  const auto* second = static_cast<volatile char*>(mem + kPage);
  for (int i = 0; i < kPage; ++i) {
    const char expected = branch == 's' && i == 1 ? '!' : 'p';
    if ((branch != 'a' && second[i] != 'z') || mem[i] != 'p' ||
        file[i] != expected) {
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
    struct stat before, after;
    if (fstat(fd, &before) || ftruncate(fd, kPage + 1) == 0 ||
        fstat(fd, &after) || after.st_size != kPage ||
        !SameTime(before.st_mtim, after.st_mtim) ||
        !SameTime(before.st_ctim, after.st_ctim) ||
        ftruncate(fd, kPage - 1) != 0 || fstat(fd, &after) ||
        !TimesChanged(before, after) || lseek(fd, 0, SEEK_END) != kPage - 1 ||
        write(fd, &branch, 1) != 1) {
      return 11;
    }
    if (open("data", O_WRONLY | O_CREAT | O_EXCL, 0600) != -1 ||
        errno != EEXIST || fstat(fd, &before)) {
      return 21;
    }
    int truncated = open("data", O_WRONLY | O_CREAT | O_TRUNC, 0600);
    file[kPage - 1] = branch;
    if (truncated < 0 || fstat(fd, &after) || after.st_size != 0 ||
        !TimesChanged(before, after) ||
        write(truncated, file, kPage) != kPage || close(truncated) != 0) {
      return 22;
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
  if (branch == 'l' &&
      (pread(fd, file, 1, 0) != -1 || errno != EIO || write(1, "E", 1) != 1)) {
    return 23;
  }
  return close(fd) == 0 ? 0 : 12;
}
