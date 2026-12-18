package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	ftplib "github.com/jlaffaye/ftp"
	ftpclient "github.com/user/go-frontol-loader/pkg/ftp"
)

// listingSequence возвращает заданные списки файлов по очереди; последний повторяется.
func listingSequence(listings ...[]*ftplib.Entry) (*ftpclient.MockClient, *int) {
	calls := 0
	return &ftpclient.MockClient{
		ListFilesFunc: func(path string) ([]*ftplib.Entry, error) {
			idx := min(calls, len(listings)-1)
			calls++
			return listings[idx], nil
		},
	}, &calls
}

func file(name string, size uint64) *ftplib.Entry {
	return &ftplib.Entry{Name: name, Type: ftplib.EntryTypeFile, Size: size}
}

func TestWaitForResponseFiles_ReturnsOnceStable(t *testing.T) {
	mock, calls := listingSequence(
		nil,
		[]*ftplib.Entry{file("response.txt", 100)},
		[]*ftplib.Entry{file("response.txt", 100)},
	)
	start := time.Now()
	_, files, _, err := waitForResponseFiles(context.Background(), mock, "/response/P13", time.Minute, time.Millisecond)
	if err != nil {
		t.Fatalf("waitForResponseFiles() error = %v", err)
	}
	if len(files) != 1 || files[0].Name != "response.txt" {
		t.Fatalf("files = %+v, want response.txt", files)
	}
	if *calls != 3 {
		t.Fatalf("list calls = %d, want 3", *calls)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("returned after %v, expected early return well before maxWait", elapsed)
	}
}

func TestWaitForResponseFiles_WaitsWhileFileGrows(t *testing.T) {
	mock, calls := listingSequence(
		[]*ftplib.Entry{file("response.txt", 10)},
		[]*ftplib.Entry{file("response.txt", 500)},
		[]*ftplib.Entry{file("response.txt", 900)},
		[]*ftplib.Entry{file("response.txt", 900)},
	)
	_, files, _, err := waitForResponseFiles(context.Background(), mock, "/response/P13", time.Minute, time.Millisecond)
	if err != nil {
		t.Fatalf("waitForResponseFiles() error = %v", err)
	}
	if files[0].Size != 900 || *calls != 4 {
		t.Fatalf("files = %+v after %d calls, want stable size 900 after 4 calls", files, *calls)
	}
}

func TestWaitForResponseFiles_IgnoresProcessedFiles(t *testing.T) {
	mock, _ := listingSequence(
		[]*ftplib.Entry{file("old.txt.processed", 50)},
		[]*ftplib.Entry{file("old.txt.processed", 50)},
		[]*ftplib.Entry{file("old.txt.processed", 50), file("response.txt", 70)},
		[]*ftplib.Entry{file("old.txt.processed", 50), file("response.txt", 70)},
	)
	all, files, skipped, err := waitForResponseFiles(context.Background(), mock, "/response/P13", time.Minute, time.Millisecond)
	if err != nil {
		t.Fatalf("waitForResponseFiles() error = %v", err)
	}
	if len(files) != 1 || files[0].Name != "response.txt" || len(all) != 2 || skipped != 1 {
		t.Fatalf("all=%d files=%+v skipped=%d", len(all), files, skipped)
	}
}

func TestWaitForResponseFiles_NoFilesUntilDeadline(t *testing.T) {
	mock, calls := listingSequence(nil)
	_, files, _, err := waitForResponseFiles(context.Background(), mock, "/response/P13", 30*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("waitForResponseFiles() error = %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("files = %+v, want none", files)
	}
	if *calls < 2 {
		t.Fatalf("list calls = %d, expected polling until deadline", *calls)
	}
}

func TestWaitForResponseFiles_ZeroWaitListsOnce(t *testing.T) {
	mock, calls := listingSequence([]*ftplib.Entry{file("response.txt", 10)})
	_, files, _, err := waitForResponseFiles(context.Background(), mock, "/response/P13", 0, time.Second)
	if err != nil || len(files) != 1 || *calls != 1 {
		t.Fatalf("files=%+v calls=%d err=%v, want single listing", files, *calls, err)
	}
}

func TestWaitForResponseFiles_ContextCanceled(t *testing.T) {
	mock, _ := listingSequence(nil)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, _, _, err := waitForResponseFiles(ctx, mock, "/response/P13", time.Minute, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestWaitForResponseFiles_ListError(t *testing.T) {
	mock := &ftpclient.MockClient{
		ListFilesFunc: func(path string) ([]*ftplib.Entry, error) { return nil, errors.New("ftp down") },
	}
	if _, _, _, err := waitForResponseFiles(context.Background(), mock, "/response/P13", time.Minute, time.Millisecond); err == nil {
		t.Fatal("expected list error")
	}
}

func TestWaitForResponseFiles_GrowingUntilDeadlineIsNotStable(t *testing.T) {
	size := uint64(0)
	mock := &ftpclient.MockClient{
		ListFilesFunc: func(path string) ([]*ftplib.Entry, error) {
			size += 10
			return []*ftplib.Entry{file("response.txt", size)}, nil
		},
	}
	if _, _, _, err := waitForResponseFiles(context.Background(), mock, "/response/P13", 20*time.Millisecond, time.Millisecond); !errors.Is(err, errResponseNotStable) {
		t.Fatalf("waitForResponseFiles() error = %v, want errResponseNotStable", err)
	}
}
