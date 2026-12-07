//go:build ios && cgo

#import "local_process_ios.h"

#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <errno.h>
#include <mach/mach.h>
#include <stdlib.h>
#include <string.h>
#include <sys/param.h>
#include <sys/sysctl.h>
#include <time.h>
#include <xpc/xpc.h>

extern void goSwiptLocalSysmonSample(
    uintptr_t handle,
    uint8_t scope,
    int64_t timestamp,
    swipt_sysmon_value *values,
    size_t rows,
    size_t columns,
    double *core_loads,
    size_t core_count
);
extern void goSwiptLocalSysmonFailed(uintptr_t handle, char *message);

extern int proc_pidpath(int pid, void *buffer, uint32_t buffer_size);

int32_t swipt_local_list_processes(swipt_local_process **out, size_t *count) {
    int mib[] = {CTL_KERN, KERN_PROC, KERN_PROC_ALL};
    struct kinfo_proc *processes = NULL;
    size_t size = 0;
    for (;;) {
        if (sysctl(mib, 3, NULL, &size, NULL, 0) != 0) {
            int code = errno;
            free(processes);
            return code;
        }
        size += size / 8;
        processes = realloc(processes, size);
        if (sysctl(mib, 3, processes, &size, NULL, 0) == 0) {
            break;
        }
        if (errno != ENOMEM) {
            int code = errno;
            free(processes);
            return code;
        }
    }
    size_t length = size / sizeof(struct kinfo_proc);
    swipt_local_process *list = calloc(length, sizeof(swipt_local_process));
    char path[4 * MAXPATHLEN];
    for (size_t index = 0; index < length; index++) {
        list[index].pid = processes[index].kp_proc.p_pid;
        if (proc_pidpath(list[index].pid, path, sizeof(path)) > 0) {
            list[index].executable = strdup(path);
        }
    }
    free(processes);
    *out = list;
    *count = length;
    return 0;
}

void swipt_local_processes_free(swipt_local_process *list, size_t count) {
    for (size_t index = 0; index < count; index++) {
        free(list[index].executable);
    }
    free(list);
}

typedef struct {
    const char *name;
    uint64_t identifier;
} sysmon_attribute;

// Native libsysmon IDs of iOS 17.3.1 to 26.6.2 (21D61, 21H16, 22G100, 23G90). iOS 27
// inserts ri_neural_footprint as process ID 67 and moves every process ID from 67 up by
// one (24A446, 24C5037i: sysmond 0x10000152c; DVTInstrumentsFoundation process table).
static const sysmon_attribute kProcessAttributes[] = {
    {"procFlags", 1},
    {"procStatus", 2},
    {"procXstatus", 3},
    {"pid", 4},
    {"ppid", 5},
    {"uid", 6},
    {"gid", 7},
    {"ruid", 8},
    {"rgid", 9},
    {"svuid", 10},
    {"svgid", 11},
    {"comm", 12},
    {"name", 13},
    {"nfiles", 14},
    {"pgid", 15},
    {"pjobc", 16},
    {"tdev", 17},
    {"tpgid", 18},
    {"nice", 19},
    {"memVirtualSize", 21},
    {"memResidentSize", 22},
    {"cpuTotalUser", 23},
    {"cpuTotalSystem", 24},
    {"threadsUser", 25},
    {"threadsSystem", 26},
    {"policy", 27},
    {"faults", 28},
    {"vmPageIns", 29},
    {"cowFaults", 30},
    {"msgSent", 31},
    {"msgRecv", 32},
    {"sysCallsMach", 33},
    {"sysCallsUnix", 34},
    {"ctxSwitch", 35},
    {"threadCount", 36},
    {"numRunning", 37},
    {"priority", 38},
    {"wqNumThreads", 39},
    {"wqRunThreads", 40},
    {"wqBlockedThreads", 41},
    {"wqState", 42},
    {"intWakeups", 46},
    {"platIdleWakeups", 47},
    {"timerWakeBin1", 48},
    {"timerWakeBin2", 49},
    {"machPortCount", 50},
    {"cpuUsage", 51},
    {"powerScore", 52},
    {"memRPrvt", 53},
    {"memRShrd", 54},
    {"responsiblePID", 55},
    {"appSleep", 56},
    {"latencyQosTier", 57},
    {"throughputQosTier", 58},
    {"memPurgeable", 59},
    {"totalEnergyScore", 60},
    {"procAge", 61},
    {"avgPowerScore", 62},
    {"startAbsTime", 63},
    {"wiredSize", 65},
    {"physFootprint", 66},
    {"memAnon", 67},
    {"memAnonPeak", 68},
    {"uniqueID", 69},
    {"parentUniqueID", 70},
    {"responsibleUniqueID", 71},
    {"diskBytesRead", 72},
    {"diskBytesWritten", 73},
    {"memCompressed", 74},
    {"coalitionID", 75},
};

static const uint64_t kShiftedProcessAttribute = 67;
static const uint64_t kProcessPID = 4;
static const uint64_t kSystemPhysMemSize = 36;
static const uint64_t kSwapUsage = UINT64_MAX;

// DVTInstrumentsFoundation fills __vmSwapUsage itself with xsw_usage.xsu_used, and with 0
// when vm.swapusage fails (24C5037i 0x2671763ec).
static const sysmon_attribute kSystemAttributes[] = {
    {"vmFreeCount", 1},
    {"vmActiveCount", 2},
    {"vmInactiveCount", 3},
    {"vmWireCount", 4},
    {"vmZeroFillCount", 5},
    {"vmReactivations", 6},
    {"vmPageIns", 7},
    {"vmPageOuts", 8},
    {"vmFaults", 9},
    {"vmCowFaults", 10},
    {"vmLookups", 11},
    {"vmHits", 12},
    {"vmPurges", 13},
    {"vmPurgeableCount", 14},
    {"vmSpeculativeCount", 15},
    {"vmDecompressions", 16},
    {"vmCompressions", 17},
    {"vmSwapIns", 18},
    {"vmSwapOuts", 19},
    {"vmCompressorPageCount", 20},
    {"vmThrottledCount", 21},
    {"threadCount", 24},
    {"diskReadOps", 25},
    {"diskWriteOps", 26},
    {"diskBytesRead", 27},
    {"diskBytesWritten", 28},
    {"netPacketsIn", 29},
    {"netBytesIn", 30},
    {"netPacketsOut", 31},
    {"netBytesOut", 32},
    {"vmExtPageCount", 33},
    {"vmIntPageCount", 34},
    {"vmTotalUncompPagesInComp", 35},
    {"physMemSize", 36},
    {"vmSize", 37},
    {"vmUsedCount", 38},
    {"__vmSwapUsage", kSwapUsage},
};

// libsysmon 24C5037i: requests and tables are OS objects; the with-error handler gets a
// borrowed table and a NULL error, or a NULL table and a C string; interval is milliseconds;
// rows and values are borrowed from the table.
typedef void (^sysmon_table_handler)(void *table, const char *error);

static void *(*sRequestCreateWithError)(uint64_t type, sysmon_table_handler handler);
static void (*sRequestAddAttribute)(void *request, uint64_t attribute);
static void (*sRequestSetInterval)(void *request, uint64_t interval);
static void (*sRequestExecute)(void *request);
static void (*sRequestCancel)(void *request);
static void (*sRelease)(void *object);
static uint64_t (*sTableGetCount)(void *table);
static void *(*sTableGetTimestamp)(void *table);
static void *(*sTableGetRow)(void *table, uint64_t index);
static void *(*sRowGetValue)(void *row, uint64_t attribute);

enum {
    kRequestProcess = 1,
    kRequestSystem = 2,
};

static NSString *loadSysmon(void) {
    static NSString *failure;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *library = dlopen("/usr/lib/libsysmon.dylib", RTLD_NOW);
        if (library == NULL) {
            failure = [NSString stringWithFormat:@"load libsysmon: %s", dlerror()];
            return;
        }
        struct {
            const char *name;
            void **function;
        } symbols[] = {
            {"sysmon_request_create_with_error", (void **)&sRequestCreateWithError},
            {"sysmon_request_add_attribute", (void **)&sRequestAddAttribute},
            {"sysmon_request_set_interval", (void **)&sRequestSetInterval},
            {"sysmon_request_execute", (void **)&sRequestExecute},
            {"sysmon_request_cancel", (void **)&sRequestCancel},
            {"sysmon_release", (void **)&sRelease},
            {"sysmon_table_get_count", (void **)&sTableGetCount},
            {"sysmon_table_get_timestamp", (void **)&sTableGetTimestamp},
            {"sysmon_table_get_row", (void **)&sTableGetRow},
            {"sysmon_row_get_value", (void **)&sRowGetValue},
        };
        for (size_t index = 0; index < sizeof(symbols) / sizeof(symbols[0]); index++) {
            *symbols[index].function = dlsym(library, symbols[index].name);
            if (*symbols[index].function == NULL) {
                failure = [NSString stringWithFormat:@"libsysmon has no %s", symbols[index].name];
                return;
            }
        }
    });
    return failure;
}

static uint64_t attributeIdentifier(const sysmon_attribute *table, size_t count, const char *name, bool shifted) {
    for (size_t index = 0; index < count; index++) {
        if (strcmp(table[index].name, name) == 0) {
            uint64_t identifier = table[index].identifier;
            return shifted && identifier >= kShiftedProcessAttribute ? identifier + 1 : identifier;
        }
    }
    return 0;
}

@interface SWLocalSysmon : NSObject {
@public
    uintptr_t handle;
    dispatch_queue_t queue;
    bool stopped;
    void *processRequest;
    void *systemRequest;
    NSData *processColumns;
    NSData *systemColumns;
    host_t host;
    NSData *previousTicks;
}
@end

@implementation SWLocalSysmon
@end

static void fillValue(swipt_sysmon_value *out, xpc_object_t value) {
    if (value == nil) {
        return;
    }
    xpc_type_t type = xpc_get_type(value);
    if (type == XPC_TYPE_UINT64) {
        out->kind = SWIPT_SYSMON_UINT64;
        out->bits = xpc_uint64_get_value(value);
    } else if (type == XPC_TYPE_INT64) {
        out->kind = SWIPT_SYSMON_INT64;
        out->bits = (uint64_t)xpc_int64_get_value(value);
    } else if (type == XPC_TYPE_DOUBLE) {
        double number = xpc_double_get_value(value);
        out->kind = SWIPT_SYSMON_DOUBLE;
        memcpy(&out->bits, &number, sizeof(number));
    } else if (type == XPC_TYPE_BOOL) {
        out->kind = SWIPT_SYSMON_BOOL;
        out->bits = xpc_bool_get_value(value) ? 1 : 0;
    } else if (type == XPC_TYPE_STRING) {
        out->kind = SWIPT_SYSMON_STRING;
        out->string = xpc_string_get_string_ptr(value);
    }
}

static size_t measureCoreLoads(SWLocalSysmon *tap, double **out) {
    natural_t count = 0;
    processor_info_array_t info = NULL;
    mach_msg_type_number_t infoCount = 0;
    if (host_processor_info(tap->host, PROCESSOR_CPU_LOAD_INFO, &count, &info, &infoCount) != KERN_SUCCESS) {
        tap->previousTicks = nil;
        return 0;
    }
    NSData *ticks = [NSData dataWithBytes:info length:sizeof(integer_t) * count * CPU_STATE_MAX];
    vm_deallocate(mach_task_self(), (vm_address_t)info, sizeof(integer_t) * infoCount);
    NSData *previous = tap->previousTicks;
    tap->previousTicks = ticks;
    if (previous == nil) {
        return 0;
    }
    double *loads = malloc(sizeof(double) * count);
    const natural_t *now = ticks.bytes;
    const natural_t *before = previous.bytes;
    for (natural_t core = 0; core < count; core++) {
        const natural_t *a = before + core * CPU_STATE_MAX;
        const natural_t *b = now + core * CPU_STATE_MAX;
        natural_t user = b[CPU_STATE_USER] - a[CPU_STATE_USER];
        natural_t system = b[CPU_STATE_SYSTEM] - a[CPU_STATE_SYSTEM];
        natural_t nice = b[CPU_STATE_NICE] - a[CPU_STATE_NICE];
        natural_t idle = b[CPU_STATE_IDLE] - a[CPU_STATE_IDLE];
        double busy = (double)user + (double)system + (double)nice;
        double total = busy + (double)idle;
        loads[core] = total == 0 ? 0 : busy / total * 100;
    }
    *out = loads;
    return count;
}

static void deliver(SWLocalSysmon *tap, uint8_t scope, void *table, const char *error) {
    if (tap->stopped) {
        return;
    }
    if (table == NULL) {
        goSwiptLocalSysmonFailed(tap->handle, (char *)error);
        return;
    }
    @autoreleasepool {
        NSData *columnData = scope == SWIPT_SYSMON_PROCESSES ? tap->processColumns : tap->systemColumns;
        const uint64_t *columns = columnData.bytes;
        size_t columnCount = columnData.length / sizeof(uint64_t);
        size_t rows = (size_t)sTableGetCount(table);
        int64_t timestamp;
        void *date = sTableGetTimestamp(table);
        if (date != NULL) {
            timestamp = xpc_date_get_value((__bridge xpc_object_t)date);
        } else {
            struct timespec now;
            clock_gettime(CLOCK_REALTIME, &now);
            timestamp = (int64_t)now.tv_sec * NSEC_PER_SEC + now.tv_nsec;
        }
        struct xsw_usage swap = {0};
        size_t swapSize = sizeof(swap);
        if (scope == SWIPT_SYSMON_SYSTEM) {
            sysctlbyname("vm.swapusage", &swap, &swapSize, NULL, 0);
        }
        swipt_sysmon_value *values = calloc(rows * columnCount, sizeof(swipt_sysmon_value));
        for (size_t row = 0; row < rows; row++) {
            void *entry = sTableGetRow(table, row);
            for (size_t column = 0; column < columnCount; column++) {
                swipt_sysmon_value *out = &values[row * columnCount + column];
                if (columns[column] == kSwapUsage) {
                    out->kind = SWIPT_SYSMON_UINT64;
                    out->bits = swap.xsu_used;
                } else if (columns[column] != 0) {
                    fillValue(out, (__bridge xpc_object_t)sRowGetValue(entry, columns[column]));
                }
            }
        }
        double *loads = NULL;
        size_t coreCount = scope == SWIPT_SYSMON_SYSTEM ? measureCoreLoads(tap, &loads) : 0;
        goSwiptLocalSysmonSample(tap->handle, scope, timestamp, values, rows, columnCount, loads, coreCount);
        free(loads);
        free(values);
    }
}

static void *startRequest(SWLocalSysmon *tap, uint8_t scope, uint64_t type, NSData *columns, uint64_t required, uint64_t interval) {
    void *request = sRequestCreateWithError(type, ^(void *table, const char *error) {
        dispatch_sync(tap->queue, ^{
            deliver(tap, scope, table, error);
        });
    });
    const uint64_t *identifiers = columns.bytes;
    for (size_t index = 0; index < columns.length / sizeof(uint64_t); index++) {
        if (identifiers[index] != 0 && identifiers[index] != kSwapUsage && identifiers[index] != required) {
            sRequestAddAttribute(request, identifiers[index]);
        }
    }
    sRequestAddAttribute(request, required);
    sRequestSetInterval(request, interval);
    return request;
}

static NSData *resolveColumns(const sysmon_attribute *table, size_t tableCount, const char *const *names, size_t count, bool shifted, bool withPID) {
    NSMutableData *columns = [NSMutableData dataWithLength:sizeof(uint64_t) * (count + (withPID ? 1 : 0))];
    uint64_t *identifiers = columns.mutableBytes;
    if (withPID) {
        *identifiers++ = kProcessPID;
    }
    for (size_t index = 0; index < count; index++) {
        identifiers[index] = attributeIdentifier(table, tableCount, names[index], shifted);
    }
    return columns;
}

void *swipt_local_sysmon_start(
    uintptr_t handle,
    uint64_t interval_ms,
    const char *const *process_attributes,
    size_t process_count,
    const char *const *system_attributes,
    size_t system_count,
    char **out_error
) {
    @autoreleasepool {
        NSString *failure = loadSysmon();
        if (failure != nil) {
            *out_error = strdup(failure.UTF8String);
            return NULL;
        }
        bool shifted = NSProcessInfo.processInfo.operatingSystemVersion.majorVersion >= 27;
        SWLocalSysmon *tap = [SWLocalSysmon new];
        tap->handle = handle;
        tap->queue = dispatch_queue_create("io.nekohasekai.swipt.sysmon", DISPATCH_QUEUE_SERIAL);
        tap->host = mach_host_self();
        tap->processColumns = resolveColumns(
            kProcessAttributes, sizeof(kProcessAttributes) / sizeof(kProcessAttributes[0]), process_attributes, process_count, shifted, true
        );
        tap->systemColumns = resolveColumns(
            kSystemAttributes, sizeof(kSystemAttributes) / sizeof(kSystemAttributes[0]), system_attributes, system_count, false, false
        );
        tap->processRequest = startRequest(tap, SWIPT_SYSMON_PROCESSES, kRequestProcess, tap->processColumns, kProcessPID, interval_ms);
        tap->systemRequest = startRequest(tap, SWIPT_SYSMON_SYSTEM, kRequestSystem, tap->systemColumns, kSystemPhysMemSize, interval_ms);
        sRequestExecute(tap->processRequest);
        sRequestExecute(tap->systemRequest);
        return (__bridge_retained void *)tap;
    }
}

void swipt_local_sysmon_stop(void *pointer) {
    SWLocalSysmon *tap = (__bridge_transfer SWLocalSysmon *)pointer;
    dispatch_sync(tap->queue, ^{
        tap->stopped = true;
    });
    sRequestCancel(tap->processRequest);
    sRequestCancel(tap->systemRequest);
    sRelease(tap->processRequest);
    sRelease(tap->systemRequest);
    mach_port_deallocate(mach_task_self(), tap->host);
}
