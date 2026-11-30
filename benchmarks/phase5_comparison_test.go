package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsyamin/flitnix/internal/audit"
	"github.com/itsyamin/flitnix/internal/server"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
)

type PerfMetric struct {
	Scenario      string  `json:"scenario"`
	Direction     string  `json:"direction"`
	FileCount     int     `json:"file_count"`
	TotalBytes    int64   `json:"total_bytes"`
	DurationMs    float64 `json:"duration_ms"`
	ThroughputMBs float64 `json:"throughput_mbs"`
	CPUTimeMs     float64 `json:"cpu_time_ms"`
	HeapAllocMB   float64 `json:"heap_alloc_mb"`
	TotalAllocMB  float64 `json:"total_alloc_mb"`
	VmHWMMB       float64 `json:"vm_hwm_mb"`
	DiskReadMB    float64 `json:"disk_read_mb"`
	DiskWriteMB   float64 `json:"disk_write_mb"`
	IntegrityPass bool    `json:"integrity_pass"`
}

func readProcIO() (readBytes, writeBytes int64) {
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "read_bytes:") {
			v := strings.TrimSpace(strings.TrimPrefix(line, "read_bytes:"))
			readBytes, _ = strconv.ParseInt(v, 10, 64)
		} else if strings.HasPrefix(line, "write_bytes:") {
			v := strings.TrimSpace(strings.TrimPrefix(line, "write_bytes:"))
			writeBytes, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return readBytes, writeBytes
}

func readProcVmHWMMB() float64 {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.ParseFloat(fields[1], 64)
				return kb / 1024.0
			}
		}
	}
	return 0
}

type patternReader struct {
	remaining int64
	chunk     []byte
}

func newPatternReader(size int64) *patternReader {
	chunk := make([]byte, 256*1024)
	for i := range chunk {
		chunk[i] = byte((i * 31) & 0xff)
	}
	return &patternReader{remaining: size, chunk: chunk}
}

func (p *patternReader) Read(dst []byte) (int, error) {
	if p.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(dst)
	if int64(n) > p.remaining {
		n = int(p.remaining)
	}
	copied := 0
	for copied < n {
		c := copy(dst[copied:n], p.chunk)
		copied += c
	}
	p.remaining -= int64(copied)
	return copied, nil
}

func patternSHA256(size int64) string {
	h := sha256.New()
	_, _ = io.Copy(h, newPatternReader(size))
	return hex.EncodeToString(h.Sum(nil))
}

func TestPhase5PerformanceComparison(t *testing.T) {
	if os.Getenv("FLITNIX_PERF_BENCH") != "1" {
		t.Skip("set FLITNIX_PERF_BENCH=1 to run the full transfer performance characterization")
	}

	baseRoot := "/var/tmp"
	if _, err := os.Stat(baseRoot); err != nil {
		baseRoot = ""
	}
	tempDir, err := os.MkdirTemp(baseRoot, "flitnix-perf-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	dataDir := filepath.Join(tempDir, "data")
	recvDir := filepath.Join(tempDir, "recv")
	_ = os.MkdirAll(dataDir, 0o755)
	_ = os.MkdirAll(recvDir, 0o755)

	sessMgr := session.NewManager(session.Config{})
	store, err := transfer.NewStore(transfer.StoreConfig{Dir: recvDir})
	if err != nil {
		t.Fatal(err)
	}
	transfers := transfer.NewService(transfer.Config{Store: store})
	coord := transfer.NewCoordinator(transfer.CoordinatorConfig{})
	reg := transfer.NewRegistry()
	dls := transfer.NewDownloadRegistry()
	auditStore, _ := audit.NewStore(filepath.Join(tempDir, "audit.db"), 1000)

	svcs := &server.Services{
		Sessions:    sessMgr,
		Transfers:   transfers,
		Coordinator: coord,
		Registry:    reg,
		Downloads:   dls,
		Audit:       auditStore,
		Bandwidth:   transfer.NewBandwidthController(0, 0),
	}

	srv := server.New(server.Config{
		ListenAddr:    "127.0.0.1:0",
		Services:      svcs,
		TransferStall: 120 * time.Second,
		DownloadStall: 120 * time.Second,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx) }()
	<-srv.Ready()

	serverURL := srv.URL()
	sess, err := sessMgr.Create()
	if err != nil {
		t.Fatal(err)
	}
	token := sess.Token()
	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
		},
		Timeout: 600 * time.Second,
	}

	var metrics []PerfMetric

	runBatchUpload := func(name string, count int, fileSize int64, streams int) PerfMetric {
		expectedSHA := patternSHA256(fileSize)
		items := make([]map[string]any, count)
		for i := 0; i < count; i++ {
			items[i] = map[string]any{
				"displayName": fmt.Sprintf("%s_%04d.bin", strings.ReplaceAll(name, " ", "_"), i),
				"size":        fileSize,
				"sha256":      expectedSHA,
			}
		}
		manifestBytes, _ := json.Marshal(map[string]any{
			"direction": "phone_to_desktop",
			"kind":      "files",
			"items":     items,
		})

		runtime.GC()
		var mBefore, mAfter runtime.MemStats
		runtime.ReadMemStats(&mBefore)
		cpuBefore := processCPUTime()
		ioReadBefore, ioWriteBefore := readProcIO()
		start := time.Now()

		req, _ := http.NewRequest("POST", serverURL+"/api/batches", bytes.NewReader(manifestBytes))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s create batch failed: %v", name, err)
		}
		var batch transfer.BatchView
		_ = json.NewDecoder(resp.Body).Decode(&batch)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("%s create batch status %d", name, resp.StatusCode)
		}

		var contentIDs []string
		for _, it := range batch.Items {
			cid, err := coord.ItemContentID(sess.Key(), batch.ID, it.ID)
			if err != nil {
				t.Fatalf("ItemContentID: %v", err)
			}
			contentIDs = append(contentIDs, cid)
		}
		if err := transfers.DecideBatchItems(contentIDs, true); err != nil {
			t.Fatalf("DecideBatchItems: %v", err)
		}
		if _, err := coord.ApproveBatch(sess.Key(), batch.ID); err != nil {
			t.Fatalf("ApproveBatch: %v", err)
		}

		allOK := true
		if streams <= 1 {
			for _, it := range batch.Items {
				putReq, _ := http.NewRequest("PUT", serverURL+"/api/batches/"+batch.ID+"/items/"+it.ID+"/content", newPatternReader(fileSize))
				putReq.Header.Set("Authorization", "Bearer "+token)
				putReq.Header.Set("Content-Type", "application/octet-stream")
				putReq.Header.Set("X-Flitnix-Compact-Ack", "1")
				putReq.ContentLength = fileSize
				putResp, err := client.Do(putReq)
				if err != nil {
					t.Fatalf("%s PUT failed: %v", name, err)
				}
				var putOut struct {
					SHA256 string `json:"sha256"`
				}
				_ = json.NewDecoder(putResp.Body).Decode(&putOut)
				putResp.Body.Close()
				if putResp.StatusCode != http.StatusOK || putOut.SHA256 != expectedSHA {
					allOK = false
				}
			}
		} else {
			var failed atomic.Bool
			sem := make(chan struct{}, streams)
			var wg sync.WaitGroup
			for _, it := range batch.Items {
				item := it
				wg.Add(1)
				sem <- struct{}{}
				go func() {
					defer wg.Done()
					defer func() { <-sem }()
					putReq, _ := http.NewRequest("PUT", serverURL+"/api/batches/"+batch.ID+"/items/"+item.ID+"/content", newPatternReader(fileSize))
					putReq.Header.Set("Authorization", "Bearer "+token)
					putReq.Header.Set("Content-Type", "application/octet-stream")
					putReq.Header.Set("X-Flitnix-Stream", "parallel")
					putReq.Header.Set("X-Flitnix-Compact-Ack", "1")
					putReq.ContentLength = fileSize
					putResp, err := client.Do(putReq)
					if err != nil {
						failed.Store(true)
						return
					}
					var putOut struct {
						SHA256 string `json:"sha256"`
					}
					_ = json.NewDecoder(putResp.Body).Decode(&putOut)
					putResp.Body.Close()
					if putResp.StatusCode != http.StatusOK || putOut.SHA256 != expectedSHA {
						failed.Store(true)
					}
				}()
			}
			wg.Wait()
			if failed.Load() {
				allOK = false
			}
		}

		elapsed := time.Since(start)
		cpuAfter := processCPUTime()
		ioReadAfter, ioWriteAfter := readProcIO()
		runtime.ReadMemStats(&mAfter)

		// Clean up received files so disk space stays free for 5GB/10GB tests
		entries, _ := os.ReadDir(recvDir)
		for _, e := range entries {
			_ = os.RemoveAll(filepath.Join(recvDir, e.Name()))
		}

		totalBytes := int64(count) * fileSize
		durMs := float64(elapsed.Microseconds()) / 1000.0
		if durMs <= 0 {
			durMs = 0.001
		}
		return PerfMetric{
			Scenario:      name,
			Direction:     "upload",
			FileCount:     count,
			TotalBytes:    totalBytes,
			DurationMs:    durMs,
			ThroughputMBs: (float64(totalBytes) / (1024 * 1024)) / (durMs / 1000.0),
			CPUTimeMs:     float64((cpuAfter - cpuBefore).Microseconds()) / 1000.0,
			HeapAllocMB:   float64(mAfter.HeapAlloc) / (1024 * 1024),
			TotalAllocMB:  float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024),
			VmHWMMB:       readProcVmHWMMB(),
			DiskReadMB:    float64(ioReadAfter-ioReadBefore) / (1024 * 1024),
			DiskWriteMB:   float64(ioWriteAfter-ioWriteBefore) / (1024 * 1024),
			IntegrityPass: allOK,
		}
	}

	runDownload := func(name string, count int, fileSize int64) PerfMetric {
		t.Logf("running download benchmark: %s", name)
		subDir := filepath.Join(dataDir, strings.ReplaceAll(name, " ", "_"))
		_ = os.MkdirAll(subDir, 0o755)
		var sourceIDs []string
		if count == 1 {
			p := filepath.Join(subDir, "dl_0000.bin")
			createBenchFile(p, fileSize)
			src, err := reg.AddFileSource(p, filepath.Base(p), "")
			if err != nil {
				t.Fatal(err)
			}
			sourceIDs = append(sourceIDs, src.ID)
		} else {
			for i := 0; i < count; i++ {
				p := filepath.Join(subDir, fmt.Sprintf("dl_%04d.bin", i))
				createBenchFile(p, fileSize)
			}
			src, err := reg.AddFolder(subDir, "")
			if err != nil {
				t.Fatal(err)
			}
			sourceIDs = append(sourceIDs, src.ID)
		}

		runtime.GC()
		var mBefore, mAfter runtime.MemStats
		runtime.ReadMemStats(&mBefore)
		cpuBefore := processCPUTime()
		ioReadBefore, ioWriteBefore := readProcIO()
		start := time.Now()

		grantBody, _ := json.Marshal(map[string]any{"sourceIds": sourceIDs})
		req, _ := http.NewRequest("POST", serverURL+"/api/download-grants", bytes.NewReader(grantBody))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s POST download-grants failed: %v", name, err)
		}
		var grantRes struct {
			DownloadURL string `json:"downloadUrl"`
			ProgressID  string `json:"progressId"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&grantRes)
		cookies := resp.Cookies()
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated || grantRes.DownloadURL == "" {
			t.Fatalf("%s download-grants status=%d url=%q", name, resp.StatusCode, grantRes.DownloadURL)
		}

		getReq, _ := http.NewRequest("GET", serverURL+grantRes.DownloadURL, nil)
		for _, c := range cookies {
			getReq.AddCookie(c)
		}
		getResp, err := client.Do(getReq)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 256*1024)
		hasher := sha256.New()
		nRead, err := io.CopyBuffer(hasher, getResp.Body, buf)
		getResp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		actualSHA := hex.EncodeToString(hasher.Sum(nil))
		// Single-file downloads deliberately use Content-Length, so HTTP/1.1
		// cannot deliver trailers. The server records the verified digest on
		// the progress resource; verify against that authoritative value.
		claimedSHA := ""
		if grantRes.ProgressID != "" {
			progReq, _ := http.NewRequest("GET", serverURL+"/api/download-progress/"+grantRes.ProgressID, nil)
			progReq.Header.Set("Authorization", "Bearer "+token)
			progResp, progErr := client.Do(progReq)
			if progErr == nil {
				var prog struct {
					State  string `json:"state"`
					SHA256 string `json:"sha256"`
				}
				_ = json.NewDecoder(progResp.Body).Decode(&prog)
				progResp.Body.Close()
				if prog.State == "completed" {
					claimedSHA = prog.SHA256
				}
			}
		}
		integrityPass := nRead >= int64(count)*fileSize && claimedSHA != "" && strings.EqualFold(claimedSHA, actualSHA)

		elapsed := time.Since(start)
		cpuAfter := processCPUTime()
		ioReadAfter, ioWriteAfter := readProcIO()
		runtime.ReadMemStats(&mAfter)

		for _, id := range sourceIDs {
			reg.Remove(id)
		}
		_ = os.RemoveAll(subDir)

		durMs := float64(elapsed.Microseconds()) / 1000.0
		if durMs <= 0 {
			durMs = 0.001
		}
		return PerfMetric{
			Scenario:      name,
			Direction:     "download",
			FileCount:     count,
			TotalBytes:    nRead,
			DurationMs:    durMs,
			ThroughputMBs: (float64(nRead) / (1024 * 1024)) / (durMs / 1000.0),
			CPUTimeMs:     float64((cpuAfter - cpuBefore).Microseconds()) / 1000.0,
			HeapAllocMB:   float64(mAfter.HeapAlloc) / (1024 * 1024),
			TotalAllocMB:  float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024),
			VmHWMMB:       readProcVmHWMMB(),
			DiskReadMB:    float64(ioReadAfter-ioReadBefore) / (1024 * 1024),
			DiskWriteMB:   float64(ioWriteAfter-ioWriteBefore) / (1024 * 1024),
			IntegrityPass: integrityPass,
		}
	}

	metrics = append(metrics, runBatchUpload("100 Small Files (1-str)", 100, 20*1024, 1))
	metrics = append(metrics, runBatchUpload("100 Small Files (4-str)", 100, 20*1024, 4))
	metrics = append(metrics, runBatchUpload("500 Small Files (1-str)", 500, 20*1024, 1))
	metrics = append(metrics, runBatchUpload("500 Small Files (4-str)", 500, 20*1024, 4))
	metrics = append(metrics, runBatchUpload("1,000 Small Files (1-str)", 1000, 20*1024, 1))
	metrics = append(metrics, runBatchUpload("1,000 Small Files (4-str)", 1000, 20*1024, 4))
	metrics = append(metrics, runBatchUpload("Medium Files (20x5MB, 1-str)", 20, 5*1024*1024, 1))
	metrics = append(metrics, runBatchUpload("Medium Files (20x5MB, 2-str)", 20, 5*1024*1024, 2))
	metrics = append(metrics, runBatchUpload("Large File (1 GB)", 1, 1*1024*1024*1024, 1))
	metrics = append(metrics, runBatchUpload("Large File (5 GB)", 1, 5*1024*1024*1024, 1))
	metrics = append(metrics, runBatchUpload("Large File (10 GB)", 1, 10*1024*1024*1024, 1))

	metrics = append(metrics, runDownload("100 Small Files (20 KB)", 100, 20*1024))
	metrics = append(metrics, runDownload("500 Small Files (20 KB)", 500, 20*1024))
	metrics = append(metrics, runDownload("1,000 Small Files (20 KB)", 1000, 20*1024))
	metrics = append(metrics, runDownload("Medium Files (20 x 5 MB)", 20, 5*1024*1024))
	metrics = append(metrics, runDownload("Large File (1 GB)", 1, 1*1024*1024*1024))
	metrics = append(metrics, runDownload("Large File (5 GB)", 1, 5*1024*1024*1024))
	metrics = append(metrics, runDownload("Large File (10 GB)", 1, 10*1024*1024*1024))

	fmt.Println("\n=========================================================================================================================================")
	fmt.Printf("%-30s | %-8s | %6s | %10s | %10s | %11s | %9s | %8s | %9s | %10s\n",
		"Scenario", "Dir", "Files", "Size (MB)", "Time (ms)", "Speed(MB/s)", "CPU (ms)", "Heap(MB)", "RSS (MB)", "DiskW (MB)")
	fmt.Println("-----------------------------------------------------------------------------------------------------------------------------------------")
	for _, m := range metrics {
		fmt.Printf("%-30s | %-8s | %6d | %10.2f | %10.1f | %11.2f | %9.1f | %8.2f | %9.2f | %10.2f\n",
			m.Scenario, m.Direction, m.FileCount, float64(m.TotalBytes)/(1024*1024),
			m.DurationMs, m.ThroughputMBs, m.CPUTimeMs, m.HeapAllocMB, m.VmHWMMB, m.DiskWriteMB)
	}
	fmt.Println("=========================================================================================================================================")

	outPath := os.Getenv("FLITNIX_PERF_OUT")
	if outPath != "" {
		b, _ := json.MarshalIndent(metrics, "", "  ")
		_ = os.WriteFile(outPath, b, 0o644)
	}
}
