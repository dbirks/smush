# Linux/dev build for the shared native engine shim (docs/ARCHITECTURE.md §11, R-01, AC-07, AC-30).
# Apple/Android build the same sources through XcodeGen/CMake; this Makefile exists for CI and for
# the C test harness (test/harness.c).
#
#   make test       build with ASan+UBSan and run the harness (also compiles the plain -O2 build)
#   make test-o2    run the plain -O2 harness build
#   make clean
#
# QuickJS-NG is compiled WITHOUT QJS_BUILD_LIBC, which excludes the whole quickjs-libc layer
# (js_std_*, js_init_module_std/os). See README.md.

QUICKJS ?= ../src
BUILD   ?= .work-native-engine-shim
CC      ?= gcc
FIXTURES ?= test/fixtures
UI_FIXTURES ?= ../../../protocol/fixtures/ui

WARN := -Wall -Wextra
# The vendored amalgamation is not clean at our warning level; silence that one file only.
QJS_WARN := -w
CPPFLAGS := -I$(QUICKJS) -I. -Itest
STD := -std=gnu11
SAN := -fsanitize=address,undefined -fno-sanitize-recover=all
CFLAGS_ASAN := $(STD) -O1 -g -fno-omit-frame-pointer $(SAN)
CFLAGS_O2 := $(STD) -O2 -g
LDLIBS := -lm -lpthread

QJS_SRC := $(QUICKJS)/quickjs-amalgam.c
SHIM_SRCS := smush_engine.c smush_host.c smush_util.c
TEST_SRCS := test/harness.c test/harness_host.c test/sdk_counter.c
SHIM_OBJS := $(notdir $(SHIM_SRCS:.c=.o))
TEST_OBJS := $(notdir $(TEST_SRCS:.c=.o))
DEPS := smush_engine.h smush_engine_extra.h smush_internal.h test/harness.h

A_OBJ := $(BUILD)/asan
O_OBJ := $(BUILD)/o2
A_BIN := $(A_OBJ)/smush_test
O_BIN := $(O_OBJ)/smush_test

.PHONY: all test test-o2 clean
all: $(A_BIN) $(O_BIN)

ifeq ($(wildcard $(QJS_SRC)),)
$(error QuickJS-NG sources missing in $(QUICKJS) — run scripts/fetch-quickjs.sh first)
endif

$(A_OBJ) $(O_OBJ):
	@mkdir -p $@

# ASan/UBSan build (the actual test target)
$(A_OBJ)/quickjs-amalgam.o: $(QJS_SRC) | $(A_OBJ)
	$(CC) $(CPPFLAGS) $(CFLAGS_ASAN) $(QJS_WARN) -c -o $@ $<
$(addprefix $(A_OBJ)/,$(SHIM_OBJS)): $(A_OBJ)/%.o: %.c $(DEPS) | $(A_OBJ)
	$(CC) $(CPPFLAGS) $(CFLAGS_ASAN) $(WARN) -c -o $@ $<
$(addprefix $(A_OBJ)/,$(TEST_OBJS)): $(A_OBJ)/%.o: test/%.c $(DEPS) | $(A_OBJ)
	$(CC) $(CPPFLAGS) $(CFLAGS_ASAN) $(WARN) -c -o $@ $<
$(A_BIN): $(A_OBJ)/quickjs-amalgam.o $(addprefix $(A_OBJ)/,$(SHIM_OBJS) $(TEST_OBJS))
	$(CC) $(CFLAGS_ASAN) -o $@ $^ $(LDLIBS)

# plain -O2 build: the shim and the harness must compile cleanly with -Wall -Wextra
$(O_OBJ)/quickjs-amalgam.o: $(QJS_SRC) | $(O_OBJ)
	$(CC) $(CPPFLAGS) $(CFLAGS_O2) $(QJS_WARN) -c -o $@ $<
$(addprefix $(O_OBJ)/,$(SHIM_OBJS)): $(O_OBJ)/%.o: %.c $(DEPS) | $(O_OBJ)
	$(CC) $(CPPFLAGS) $(CFLAGS_O2) $(WARN) -c -o $@ $<
$(addprefix $(O_OBJ)/,$(TEST_OBJS)): $(O_OBJ)/%.o: test/%.c $(DEPS) | $(O_OBJ)
	$(CC) $(CPPFLAGS) $(CFLAGS_O2) $(WARN) -c -o $@ $<
$(O_BIN): $(O_OBJ)/quickjs-amalgam.o $(addprefix $(O_OBJ)/,$(SHIM_OBJS) $(TEST_OBJS))
	$(CC) $(CFLAGS_O2) -o $@ $^ $(LDLIBS)

test: $(A_BIN) $(O_BIN)
	@$(A_BIN) $(FIXTURES) $(UI_FIXTURES)

test-o2: $(O_BIN)
	@$(O_BIN) $(FIXTURES) $(UI_FIXTURES)

clean:
	rm -rf $(BUILD)
