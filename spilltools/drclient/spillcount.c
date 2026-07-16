/* spillcount: DynamoRIO client that counts executions of a fixed set of
 * instruction PCs (register spill/reload sites emitted by the modified Go
 * compiler; see $GOROOT/src/cmd/internal/obj/spillmap.go).
 *
 * Environment:
 *   SPILL_PCS  file containing one absolute hex PC per line (with or
 *              without 0x prefix). The target must be a non-PIE binary so
 *              that these addresses match runtime addresses.
 *   SPILL_OUT  output path prefix; the client writes <SPILL_OUT>.<pid>
 *              containing "0x<pc> <count>" lines at process exit.
 *
 * Counters are 64-bit and incremented with LOCK ADD, so counts are exact
 * even with concurrent threads.
 */

#include "dr_api.h"
#include "drmgr.h"
#include "drx.h"

#include <stdlib.h>
#include <string.h>

static app_pc *pcs;      /* sorted */
static uint64 *counts;   /* parallel to pcs */
static size_t npcs;
static char out_prefix[512];

static int
compare_pc(const void *a, const void *b)
{
    app_pc x = *(const app_pc *)a, y = *(const app_pc *)b;
    return x < y ? -1 : x > y ? 1 : 0;
}

static int
find_pc(app_pc pc)
{
    size_t lo = 0, hi = npcs;
    while (lo < hi) {
        size_t mid = lo + (hi - lo) / 2;
        if (pcs[mid] < pc)
            lo = mid + 1;
        else
            hi = mid;
    }
    if (lo < npcs && pcs[lo] == pc)
        return (int)lo;
    return -1;
}

static void
load_pcs(const char *path)
{
    file_t f = dr_open_file(path, DR_FILE_READ);
    DR_ASSERT_MSG(f != INVALID_FILE, "cannot open SPILL_PCS file");
    uint64 sz;
    bool ok = dr_file_size(f, &sz);
    DR_ASSERT(ok);
    char *buf = dr_global_alloc((size_t)sz + 1);
    ssize_t n = dr_read_file(f, buf, (size_t)sz);
    DR_ASSERT(n == (ssize_t)sz);
    buf[sz] = '\0';
    dr_close_file(f);

    /* Count lines to size the arrays. */
    size_t cap = 0;
    for (char *p = buf; *p; p++)
        if (*p == '\n')
            cap++;
    cap++; /* possible unterminated last line */

    pcs = dr_global_alloc(cap * sizeof(app_pc));
    counts = dr_global_alloc(cap * sizeof(uint64));
    memset(counts, 0, cap * sizeof(uint64));

    npcs = 0;
    char *p = buf;
    while (*p) {
        char *end;
        unsigned long long v = strtoull(p, &end, 16);
        if (end != p && v != 0)
            pcs[npcs++] = (app_pc)(ptr_uint_t)v;
        p = end;
        while (*p && *p != '\n')
            p++;
        if (*p == '\n')
            p++;
    }
    dr_global_free(buf, (size_t)sz + 1);

    qsort(pcs, npcs, sizeof(app_pc), compare_pc);
}

static dr_emit_flags_t
event_app_instruction(void *drcontext, void *tag, instrlist_t *bb, instr_t *instr,
                      bool for_trace, bool translating, void *user_data)
{
    if (!instr_is_app(instr))
        return DR_EMIT_DEFAULT;
    int i = find_pc(instr_get_app_pc(instr));
    if (i >= 0) {
        /* SPILL_SLOT_MAX+1 requests drmgr-managed slot mangling. */
        drx_insert_counter_update(drcontext, bb, instr, SPILL_SLOT_MAX + 1,
                                  &counts[i], 1,
                                  DRX_COUNTER_64BIT | DRX_COUNTER_LOCK);
    }
    return DR_EMIT_DEFAULT;
}

static void
event_exit(void)
{
    char path[600];
    dr_snprintf(path, sizeof(path), "%s.%d", out_prefix, dr_get_process_id());
    path[sizeof(path) - 1] = '\0';
    file_t f = dr_open_file(path, DR_FILE_WRITE_OVERWRITE);
    if (f != INVALID_FILE) {
        for (size_t i = 0; i < npcs; i++) {
            if (counts[i] != 0)
                dr_fprintf(f, "0x%zx %llu\n", (ptr_uint_t)pcs[i],
                           (unsigned long long)counts[i]);
        }
        dr_close_file(f);
    }
    drx_exit();
    drmgr_exit();
}

DR_EXPORT void
dr_client_main(client_id_t id, int argc, const char *argv[])
{
    dr_set_client_name("spillcount", "https://example.invalid");
    bool ok = drmgr_init() && drx_init();
    DR_ASSERT(ok);

    const char *pcs_path = getenv("SPILL_PCS");
    const char *out = getenv("SPILL_OUT");
    DR_ASSERT_MSG(pcs_path != NULL, "SPILL_PCS not set");
    DR_ASSERT_MSG(out != NULL, "SPILL_OUT not set");
    dr_snprintf(out_prefix, sizeof(out_prefix), "%s", out);
    out_prefix[sizeof(out_prefix) - 1] = '\0';

    load_pcs(pcs_path);

    ok = drmgr_register_exit_event(event_exit) &&
        drmgr_register_bb_instrumentation_event(NULL, event_app_instruction, NULL);
    DR_ASSERT(ok);
}
