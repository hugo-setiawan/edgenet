// aggusage reads Alibaba cluster-trace-v2018 container_usage rows from
// stdin and writes, per application (app_du) and time bucket, the number of
// containers that reported and their summed CPU usage in cores. CPU usage
// of a container in a bucket is the mean of its cpu_util_percent samples in
// that bucket times its cpu_request. Rows may come in any order: the
// published file interleaves containers, so samples are first collected in
// a dense container x bucket array (about 1.2 GB of memory).
//
// Usage: tar -xzOf container_usage.tar.gz | aggusage container_meta.csv 300 > usage_by_app.csv
package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"fmt"
	"os"
	"strconv"
)

const maxTime = 800000 // seconds; upper bound, rows beyond it are counted as bad

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: aggusage container_meta.csv bucket_seconds < container_usage.csv")
		os.Exit(2)
	}
	bucketSec, err := strconv.Atoi(os.Args[2])
	if err != nil || bucketSec <= 0 {
		fmt.Fprintln(os.Stderr, "bad bucket size")
		os.Exit(2)
	}
	nb := maxTime/bucketSec + 1

	// container -> (app index, cpu_request in 1/100 core), last record wins.
	f, err := os.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	type meta struct {
		app int
		req float64
	}
	containers := map[string]meta{}
	appIdx := map[string]int{}
	var apps []string
	r := csv.NewReader(bufio.NewReader(f))
	for {
		rec, err := r.Read()
		if err != nil {
			break
		}
		a, ok := appIdx[rec[3]]
		if !ok {
			a = len(apps)
			appIdx[rec[3]] = a
			apps = append(apps, rec[3])
		}
		req, _ := strconv.ParseFloat(rec[5], 64)
		containers[rec[0]] = meta{a, req}
	}
	f.Close()

	// Container index and dense per-(container, bucket) accumulators.
	cidx := make(map[string]int, len(containers))
	cmeta := make([]meta, 0, len(containers))
	for id, m := range containers {
		cidx[id] = len(cmeta)
		cmeta = append(cmeta, m)
	}
	sums := make([]float32, len(cmeta)*nb)
	ns := make([]uint16, len(cmeta)*nb)

	var rows, unknown, badLines, badTime, badUtil, saturated int64
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		rows++
		// container_id,machine_id,time_stamp,cpu_util_percent,...
		f1 := bytes.IndexByte(line, ',')
		if f1 < 0 {
			badLines++
			continue
		}
		rest := line[f1+1:]
		f2 := bytes.IndexByte(rest, ',')
		if f2 < 0 {
			badLines++
			continue
		}
		rest = rest[f2+1:]
		f3 := bytes.IndexByte(rest, ',')
		if f3 < 0 {
			badLines++
			continue
		}
		tsField, rest := rest[:f3], rest[f3+1:]
		f4 := bytes.IndexByte(rest, ',')
		if f4 < 0 {
			f4 = len(rest)
		}
		c, ok := cidx[string(line[:f1])]
		if !ok {
			unknown++
			continue
		}
		ts, err1 := strconv.ParseFloat(string(tsField), 64)
		if err1 != nil || ts < 0 || ts >= maxTime {
			badTime++
			continue
		}
		util, err2 := strconv.ParseFloat(string(rest[:f4]), 64)
		if err2 != nil || util < 0 || util > 100 {
			badUtil++
			continue
		}
		i := c*nb + int(ts)/bucketSec
		if ns[i] == 65535 {
			saturated++
			continue
		}
		sums[i] += float32(util)
		ns[i]++
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "read error:", err)
		os.Exit(1)
	}

	cores := make([]float64, len(apps)*nb)
	count := make([]int32, len(apps)*nb)
	for c, m := range cmeta {
		for b := 0; b < nb; b++ {
			i := c*nb + b
			if ns[i] == 0 {
				continue
			}
			j := m.app*nb + b
			cores[j] += float64(sums[i]) / float64(ns[i]) / 100 * m.req / 100
			count[j]++
		}
	}

	w := bufio.NewWriter(os.Stdout)
	fmt.Fprintln(w, "app_du,bucket_start_s,containers,cpu_cores")
	for a, name := range apps {
		for b := 0; b < nb; b++ {
			i := a*nb + b
			if count[i] > 0 {
				fmt.Fprintf(w, "%s,%d,%d,%.4f\n", name, b*bucketSec, count[i], cores[i])
			}
		}
	}
	w.Flush()
	fmt.Fprintf(os.Stderr, "rows=%d unknown_container_rows=%d bad_lines=%d bad_time=%d bad_util=%d saturated=%d\n",
		rows, unknown, badLines, badTime, badUtil, saturated)
}
